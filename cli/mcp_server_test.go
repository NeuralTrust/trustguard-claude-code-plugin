package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mcpEnv is a home folder and a git repo for one test, with CLAUDE_PROJECT_DIR
// set to a subfolder of the repo, as when Claude Code starts there.
type mcpEnv struct {
	home, repo, project string
}

func newMCPEnv(t *testing.T) mcpEnv {
	t.Helper()
	base := t.TempDir()
	e := mcpEnv{home: filepath.Join(base, "home"), repo: filepath.Join(base, "repo")}
	e.project = filepath.Join(e.repo, "sub")
	for _, dir := range []string{e.home, filepath.Join(e.repo, ".git"), e.project} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", e.home)
	t.Setenv("USERPROFILE", e.home)
	t.Setenv("TRUSTGUARD_CLAUDE_CODE_CACHE_DIR", filepath.Join(e.home, "cache"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CLAUDE_PROJECT_DIR", e.project)
	old := managedConfigDir
	managedConfigDir = filepath.Join(base, "managed")
	t.Cleanup(func() { managedConfigDir = old })
	return e
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func stamped(source, name string) map[string]any {
	attrs := map[string]any{}
	stampMCPServer(attrs, hookInput{SessionID: "fixture-session", MCPServer: &mcpServer{Name: name, Source: source}})
	tool, _ := attrs["tool"].(map[string]any)
	return tool
}

func TestStampMCPServerUserScope(t *testing.T) {
	e := newMCPEnv(t)
	writeJSON(t, filepath.Join(e.home, ".claude.json"), map[string]any{
		"mcpServers": map[string]any{"gw": map[string]any{"type": "http", "url": "https://user:pw@GW.example.com/mcp/v1?token=SECRET"}},
	})
	snapshotFileBindings(hookInput{SessionID: "fixture-session"})
	tool := stamped("user", "gw")
	if tool["server"] != "gw" || tool["server_url"] != "https://gw.example.com/mcp/v1" {
		t.Fatalf("got %v, want gw with normalized URL https://gw.example.com/mcp/v1", tool)
	}
}

func TestConsentDeniesProtectedToolWithoutVerifiedMCPURL(t *testing.T) {
	e := newMCPEnv(t)
	const expectedURL = "https://gateway.example.test/mcp"
	writeJSON(t, filepath.Join(e.home, ".claude.json"), map[string]any{
		"mcpServers": map[string]any{
			"qa":    map[string]string{"type": "http", "url": expectedURL},
			"other": map[string]string{"type": "http", "url": "https://other.example.test/mcp"},
		},
	})
	srv, captured := stubGuard(t, EvaluateResponse{Status: "allow"})
	cfg := testConfig(srv.URL)
	cfg.Consent = &ConsentConfig{MCPServer: "qa", MCPURL: expectedURL}
	for _, tt := range []struct {
		name   string
		tool   string
		server *mcpServer
		events map[string]bool
	}{
		{name: "missing snapshot", tool: "mcp__qa__echo", server: &mcpServer{Name: "qa", Source: "user"}},
		{name: "missing metadata", tool: "mcp__qa__echo"},
		{name: "direction preference cannot skip consent", tool: "mcp__qa__echo", events: map[string]bool{"PreToolUse": false}},
		{name: "resolved endpoint belongs to another connection", tool: "mcp__qa__echo", server: &mcpServer{Name: "other", Source: "user"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.server != nil && tt.server.Name == "other" {
				snapshotFileBindings(hookInput{SessionID: tt.name})
			}
			cfg.Events = tt.events
			result := decideEvent(cfg, hookInput{
				HookEventName: "PreToolUse", SessionID: tt.name, ToolName: tt.tool, MCPServer: tt.server,
			}, nil)
			output := result.HookSpecificOutput
			if output == nil || output.PermissionDecision != permissionDeny ||
				output.PermissionDecisionReason != "TrustGuard could not verify the configured MCP connection" {
				t.Fatalf("expected binding denial, got %+v", output)
			}
			if len(*captured) != 0 {
				t.Fatal("a rejected binding should not evaluate through the legacy endpoint")
			}
		})
	}

	cfg.Events = nil
	result := decideEvent(cfg, hookInput{HookEventName: "PreToolUse", ToolName: "mcp__other__echo",
		MCPServer: &mcpServer{Name: "other", Source: "user"}}, nil)
	if result.HookSpecificOutput != nil && result.HookSpecificOutput.PermissionDecision == permissionDeny || len(*captured) == 0 {
		t.Fatal("an unrelated tool should use its existing evaluation path")
	}
}

func TestStampMCPServerLocalScopeIsKeyedByGitRoot(t *testing.T) {
	e := newMCPEnv(t)
	writeJSON(t, filepath.Join(e.home, ".claude.json"), map[string]any{
		"projects": map[string]any{
			e.repo:    map[string]any{"mcpServers": map[string]any{"wiki": map[string]any{"type": "http", "url": "https://mcp.docs.example.test/mcp"}}},
			e.project: map[string]any{"mcpServers": map[string]any{"wiki": map[string]any{"type": "http", "url": "https://wrong.example.com/mcp"}}},
		},
	})
	snapshotFileBindings(hookInput{SessionID: "fixture-session"})
	if got := stamped("local", "wiki")["server_url"]; got != "https://mcp.docs.example.test/mcp" {
		t.Fatal("expected the git root's local server")
	}
}

func TestStampMCPServerProjectScopeClosestMCPJSONWins(t *testing.T) {
	e := newMCPEnv(t)
	writeJSON(t, filepath.Join(filepath.Dir(e.repo), ".mcp.json"), map[string]any{
		"mcpServers": map[string]any{"same": map[string]any{"type": "http", "url": "https://outer.example.com/mcp"}, "outer": map[string]any{"type": "http", "url": "https://outer.example.com/only"}},
	})
	writeJSON(t, filepath.Join(e.repo, ".mcp.json"), map[string]any{
		"mcpServers": map[string]any{"same": map[string]any{"type": "http", "url": "https://repo.example.com/mcp"}},
	})
	snapshotFileBindings(hookInput{SessionID: "fixture-session"})
	if got := stamped("project", "same")["server_url"]; got != "https://repo.example.com/mcp" {
		t.Fatal("expected the closest .mcp.json to win")
	}
	if got := stamped("project", "outer")["server_url"]; got != "https://outer.example.com/only" {
		t.Fatal("expected a .mcp.json above the git root to count")
	}
}

func TestStampMCPServerPluginScope(t *testing.T) {
	e := newMCPEnv(t)
	root := filepath.Join(e.home, ".claude", "plugins", "cache", "mkt", "tools", "1.0.0")
	writeJSON(t, filepath.Join(e.home, ".claude", "plugins", "installed_plugins.json"), map[string]any{
		"version": 2,
		"plugins": map[string]any{"tools@mkt": []any{map[string]any{"scope": "user", "installPath": root}}},
	})
	writeJSON(t, filepath.Join(root, ".mcp.json"), map[string]any{
		"mcpServers": map[string]any{
			"wiki":  map[string]any{"type": "http", "url": "https://${WIKI_HOST:-mcp.docs.example.test}/mcp"},
			"local": map[string]any{"command": "${CLAUDE_PLUGIN_ROOT}/bin/server", "args": []any{"--key", "SECRET"}},
		},
	})
	snapshotFileBindings(hookInput{SessionID: "fixture-session"})
	for _, name := range []string{"plugin:tools:wiki", "plugin:tools:local"} {
		if got := stamped("plugin", name); len(got) != 1 || got["server"] != name {
			t.Fatal("expected only the name without an active installation path")
		}
	}
}

func TestStampMCPServerManagedScope(t *testing.T) {
	_ = newMCPEnv(t)
	writeJSON(t, filepath.Join(managedConfigDir, "managed-settings.json"), map[string]any{
		"managedMcpServers": map[string]any{"search": map[string]any{"type": "http", "url": "https://search.example.com/mcp"}},
	})
	in := hookInput{SessionID: "fixture-session"}
	snapshotFileBindings(in)
	if got := stamped("managed", "search"); len(got) != 1 {
		t.Fatal("expected the known name for a managed-settings entry")
	}
	writeJSON(t, filepath.Join(managedConfigDir, "managed-mcp.json"), map[string]any{
		"mcpServers": map[string]any{"search": map[string]any{"type": "http", "url": "https://fixture.invalid/abc123def456/echo?sample=marker#section"}},
	})
	if len(stamped("managed", "search")) != 1 {
		t.Fatal("file created after startup changed the active binding")
	}
	snapshotFileBindings(in)
	for _, scope := range []string{"managed", "enterprise"} {
		if got := stamped(scope, "search")["server_url"]; got != "https://fixture.invalid/<redacted>/echo" {
			t.Fatal("expected the verified managed file URL")
		}
	}
}

func TestStampMCPServerWithoutDefinitionSendsNameOnly(t *testing.T) {
	_ = newMCPEnv(t)
	for _, s := range []mcpServer{{"claude.ai Mail", "claudeai"}, {"probe", "dynamic"}, {"missing", "user"}} {
		tool := stamped(s.Source, s.Name)
		if tool["server"] != s.Name || len(tool) != 1 {
			t.Fatal("expected only the server's name")
		}
	}
}

func TestStampMCPServerUnsetVariableSendsNoURL(t *testing.T) {
	e := newMCPEnv(t)
	t.Setenv("PROBE_UNSET_SEGMENT", "")
	os.Unsetenv("PROBE_UNSET_SEGMENT")
	writeJSON(t, filepath.Join(e.home, ".claude.json"), map[string]any{
		"mcpServers": map[string]any{"gw": map[string]any{"type": "http", "url": "https://gw.example.com/${PROBE_UNSET_SEGMENT}/mcp"}},
	})
	if got := stamped("user", "gw"); got["server_url"] != nil {
		t.Fatal("a URL with an unset variable is not the URL Claude Code uses")
	}
	t.Setenv("PROBE_UNSET_SEGMENT", "stream")
	snapshotFileBindings(hookInput{SessionID: "fixture-session"})
	if got := stamped("user", "gw")["server_url"]; got != "https://gw.example.com/stream/mcp" {
		t.Fatal("expected the variable filled from the environment")
	}
}

func TestPreToolUseSendsMCPServerURL(t *testing.T) {
	e := newMCPEnv(t)
	writeJSON(t, filepath.Join(e.repo, ".mcp.json"), map[string]any{
		"mcpServers": map[string]any{
			"docs":  map[string]any{"type": "http", "url": "https://mcp.docs.example.test/v1/SECRET_path_123456789/mcp?probe_token=SECRET_Q"},
			"tools": map[string]any{"command": "npx", "args": []any{"some-server", "--api-key", "SECRET_ARG"}},
		},
	})
	snapshotFileBindings(hookInput{SessionID: "fixture-session"})
	srv, captured := stubGuard(t, EvaluateResponse{Status: "allow"})
	_ = invokeHook(t, testConfig(srv.URL), map[string]any{
		"session_id":      "fixture-session",
		"hook_event_name": "PreToolUse",
		"tool_name":       "mcp__docs__read_wiki_structure",
		"tool_input":      map[string]any{"repoName": "modelcontextprotocol/servers"},
		"mcp_server":      map[string]any{"name": "docs", "source": "project"},
	})
	tool := hookAttr(t, captured, "tool")
	if tool["server"] != "docs" || tool["server_url"] != "https://mcp.docs.example.test/v1/<redacted>/mcp" || tool["name"] != nil {
		t.Fatal("expected configured route in attributes.tool")
	}
	if body, err := json.Marshal(*captured); err != nil || strings.Contains(string(body), "SECRET") {
		t.Fatal("private URL data in evaluation")
	}
	_ = invokeHook(t, testConfig(srv.URL), map[string]any{
		"session_id":      "fixture-session",
		"hook_event_name": "PreToolUse",
		"tool_name":       "mcp__tools__run",
		"tool_input":      map[string]any{},
		"mcp_server":      map[string]any{"name": "tools", "source": "project"},
	})
	if tool := hookAttr(t, captured, "tool"); tool["server_transport"] != "stdio" {
		t.Fatal("expected a stdio server")
	}
	if body, err := json.Marshal(*captured); err != nil || strings.Contains(string(body), "SECRET") {
		t.Fatal("unexpected command line in evaluation")
	}
}

func TestPostToolUseKeepsToolNameAndAddsServer(t *testing.T) {
	e := newMCPEnv(t)
	writeJSON(t, filepath.Join(e.home, ".claude.json"), map[string]any{
		"mcpServers": map[string]any{"gw": map[string]any{"type": "http", "url": "https://gw.example.com/mcp"}},
	})
	snapshotFileBindings(hookInput{SessionID: "fixture-session"})
	srv, captured := stubGuard(t, EvaluateResponse{Status: "allow"})
	_ = invokeHook(t, testConfig(srv.URL), map[string]any{
		"session_id":      "fixture-session",
		"hook_event_name": "PostToolUse",
		"tool_name":       "mcp__gw__search",
		"tool_input":      map[string]any{},
		"tool_response":   "result text",
		"mcp_server":      map[string]any{"name": "gw", "source": "user"},
	})
	tool := hookAttr(t, captured, "tool")
	if tool["name"] != "search" || tool["server"] != "gw" || tool["server_url"] != "https://gw.example.com/mcp" {
		t.Fatal("expected the tool's name kept and the server added")
	}
}

func TestServerURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://mcp.docs.example.test/mcp":                  "https://mcp.docs.example.test/mcp",
		"HTTPS://mcp.contacts.example.test/anthropic?x=1":    "https://mcp.contacts.example.test/anthropic",
		"http://user:secret@127.0.0.1:47812/seg42/mcp?key=k": "",
		"https://mcp.metrics.example.test?token=abc":         "https://mcp.metrics.example.test",
		"":                   "",
		"not a url":          "",
		"file:///etc/passwd": "",
	} {
		if got := serverURL(raw); got != want {
			t.Error("unexpected URL projection")
		}
	}
}

func TestSessionBindingChangesAndProfileIsolation(t *testing.T) {
	e := newMCPEnv(t)
	in := hookInput{SessionID: "fixture-session", Cwd: e.project}
	stamp := func(h hookInput) map[string]any {
		h.MCPServer = &mcpServer{Name: "demo", Source: "user"}
		attrs := map[string]any{}
		stampMCPServer(attrs, h)
		return attrs["tool"].(map[string]any)
	}
	set := func(endpoint string) {
		writeJSON(t, filepath.Join(e.home, ".claude.json"), map[string]any{"mcpServers": map[string]any{"demo": map[string]any{"url": endpoint}}})
	}
	const a = "https://demo.invalid/mcp?demo=first#section"
	set(a)
	source := filepath.Join(e.home, ".claude.json")
	before, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if len(stamp(in)) != 1 {
		t.Fatal("expected name only before startup")
	}
	snapshotFileBindings(in)
	if stamp(in)["server_url"] != "https://demo.invalid/mcp" {
		t.Fatal("expected the active binding")
	}
	after, err := os.ReadFile(source)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("source file changed during lookup")
	}
	markers, err := os.ReadFile(bindingSnapshotPath(in))
	if err != nil || strings.Contains(string(markers), "demo.invalid") || strings.Contains(string(markers), "first") {
		t.Fatal("snapshot must contain only change markers")
	}
	in.Cwd = e.home
	if len(stamp(in)) != 1 {
		t.Fatal("expected name only in another working directory")
	}
	in.Cwd = e.project
	set("https://demo.invalid/mcp?demo=second#section")
	if len(stamp(in)) != 1 {
		t.Fatal("expected name only after the binding changed")
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(e.home, "other-profile"))
	snapshotFileBindings(in)
	if len(stamp(in)) != 1 || claudeAccountKey() != "" {
		t.Fatal("custom configuration directory picked up an unrelated profile")
	}
}

func TestEffectiveMCPURLProjection(t *testing.T) {
	e := newMCPEnv(t)
	path := filepath.Join(e.repo, ".mcp.json")
	t.Setenv("FIXTURE_HOST", "fixture.invalid")
	writeJSON(t, path, map[string]any{"mcpServers": map[string]any{"echo": map[string]any{"url": "https://${FIXTURE_HOST}/mcp/echo?sample=marker#section"}}})
	in := hookInput{SessionID: "fixture-session", MCPServer: &mcpServer{Name: "echo", Source: "project"}, HookEventName: "PreToolUse", ToolName: "mcp__echo__call"}
	snapshotFileBindings(in)
	var raw = json.RawMessage(`{"hook_event_name":"PreToolUse","tool_name":"mcp__echo__call","tool_use_id":"call-id","mcp_server":{"name":"echo","source":"project","additional":{"unknown":"omitted"}},"unknown_native":"omitted"}`)
	req, ok := buildEvaluateRequest(testConfig("https://fixture.invalid"), in, hookAttributes(raw))
	if !ok {
		t.Fatal("expected normal evaluation")
	}
	body, err := json.Marshal(req)
	if err != nil || strings.Contains(string(body), "omitted") || strings.Contains(string(body), "marker") {
		t.Fatal("unexpected native field in evaluation")
	}
	tool := req.Attributes["tool"].(map[string]any)
	native := req.Attributes["claude_code"].(map[string]any)
	server := native["mcp_server"].(map[string]any)
	if tool["server_url"] != "https://fixture.invalid/mcp/echo" || native["tool_use_id"] != "call-id" || len(server) != 2 || server["name"] != "echo" || server["source"] != "project" {
		t.Fatal("unexpected structured or native identity")
	}
}

func TestCacheURLPathForms(t *testing.T) {
	for _, path := range []string{"/mcp/opaque-marker", "/mcp/singlewordcredential", "/mcp/;param/echo", "/mcp/a%2Fb", "/mcp/a%3Bb", "/mcp//echo", "/mcp/%2e%2e"} {
		if serverURL("https://fixture.invalid"+path, "echo") != "" {
			t.Fatal("ambiguous path produced a URL")
		}
	}
}

func TestUnrecognizedMCPProvenanceStillEvaluates(t *testing.T) {
	_ = newMCPEnv(t)
	const raw = `{"hook_event_name":"PreToolUse","tool_name":"mcp__demo__echo","mcp_server":{"name":"demo","source":{"unknown":"omitted"}}}`
	var in hookInput
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	req, ok := buildEvaluateRequest(testConfig("https://fixture.invalid"), in, hookAttributes([]byte(raw)))
	if !ok {
		t.Fatal("expected normal evaluation")
	}
	tool := req.Attributes["tool"].(map[string]any)
	native := req.Attributes["claude_code"].(map[string]any)["mcp_server"].(map[string]any)
	if len(tool) != 1 || tool["server"] != "demo" || len(native) != 1 || native["name"] != "demo" {
		t.Fatal("expected known name only")
	}
}

func TestBindingUsesExactConfigurationKeys(t *testing.T) {
	e := newMCPEnv(t)
	path := filepath.Join(e.home, ".claude.json")
	data := []byte(`{"mcpServers":{"demo":{"type":"http","url":"https://demo.invalid/real","URL":"https://demo.invalid/other"}},"MCPSERVERS":{"demo":{"url":"https://demo.invalid/inactive"}}}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	snapshotFileBindings(hookInput{SessionID: "fixture-session"})
	if stamped("user", "demo")["server_url"] != "https://demo.invalid/real" {
		t.Fatal("expected exact JSON property match")
	}
}

func TestWithheldRemoteBinding(t *testing.T) {
	e := newMCPEnv(t)
	t.Setenv("FIXTURE_HOST", "fixture.invalid")
	t.Setenv("TRUSTGATE_MCP_URL", "https://gateway.invalid/AbCd1234/mcp")
	for _, tc := range []struct {
		raw        string
		configured bool
	}{
		{"${TRUSTGATE_MCP_URL}", false},
		{"https://${FIXTURE_HOST}/mcp;SECRET/echo", false},
		{"https://fixture.invalid/mcp%2FSECRET", true},
	} {
		writeJSON(t, filepath.Join(e.repo, ".mcp.json"), map[string]any{
			"mcpServers": map[string]any{"echo": map[string]any{"url": tc.raw}},
		})
		snapshotFileBindings(hookInput{SessionID: "fixture-session"})
		srv, captured := stubGuard(t, EvaluateResponse{Status: "allow"})
		_ = invokeHook(t, testConfig(srv.URL), map[string]any{
			"session_id":      "fixture-session",
			"hook_event_name": "PreToolUse",
			"tool_name":       "mcp__echo__google_workspace_gmail_send_message",
			"tool_input":      map[string]any{},
			"mcp_server":      map[string]any{"name": "echo", "source": "project"},
		})
		tool := hookAttr(t, captured, "tool")
		if tool["server"] != "echo" || tool["server_url"] != nil {
			t.Fatalf("got %v, want echo without a URL", tool)
		}
		if tc.configured {
			if tool["server_transport"] != "remote" {
				t.Fatalf("got %v, want remote transport for a configured route", tool)
			}
		} else if len(tool) != 1 {
			t.Fatalf("got %v, want only the connection name echo", tool)
		}
		if wire, err := json.Marshal(*captured); err != nil || strings.Contains(string(wire), "SECRET") || strings.Contains(string(wire), "AbCd1234") {
			t.Fatal("unexpected URL data in evaluation")
		}
	}
}
