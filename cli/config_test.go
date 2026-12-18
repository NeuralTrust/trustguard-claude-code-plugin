package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnvFillsConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TRUSTGUARD_CLAUDE_CODE_SYSTEM_CONFIG", filepath.Join(dir, "missing-system.json"))
	t.Setenv("TRUSTGUARD_CLAUDE_CODE_CONFIG", filepath.Join(dir, "missing-user.json"))
	t.Setenv("TRUSTGUARD_API_KEY", "tgk_env")
	t.Setenv("TRUSTGUARD_DATA_URL", "https://env.example")
	t.Setenv("TRUSTGUARD_FAIL_MODE", "closed")

	cfg := loadConfig()
	if cfg.APIKey != "tgk_env" || cfg.DataURL != "https://env.example" || cfg.FailMode != "closed" {
		t.Fatalf("env not applied: %+v", cfg)
	}
}

func TestManagedModeLocksKeyFields(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "system.json")
	user := filepath.Join(dir, "user.json")
	if err := os.WriteFile(system, []byte(`{"api_key":"tgk_managed","data_url":"https://managed.example","fail_mode":"closed","consent":{"mcp_server":"qa","mcp_url":"https://mcp.example/mcp","token_file":"/managed/token"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(user, []byte(`{"api_key":"tgk_user","data_url":"https://user.example","fail_mode":"open","timeout_ms":1234,"consent":{"mcp_server":"other","mcp_url":"https://other.example/mcp","token_file":"/user/token"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TRUSTGUARD_CLAUDE_CODE_SYSTEM_CONFIG", system)
	t.Setenv("TRUSTGUARD_CLAUDE_CODE_CONFIG", user)
	t.Setenv("TRUSTGUARD_API_KEY", "tgk_env")
	t.Setenv("TRUSTGUARD_DATA_URL", "https://env.example")
	t.Setenv("TRUSTGUARD_FAIL_MODE", "open")

	cfg := loadConfig()
	if !cfg.managed {
		t.Fatal("expected managed mode")
	}
	if cfg.APIKey != "tgk_managed" || cfg.DataURL != "https://managed.example" || cfg.FailMode != "closed" {
		t.Fatalf("locked fields overridden: %+v", cfg)
	}
	if cfg.TimeoutMS != 1234 {
		t.Fatalf("soft pref timeout_ms not applied, got %d", cfg.TimeoutMS)
	}
	if cfg.Consent == nil || *cfg.Consent != (ConsentConfig{MCPServer: "qa", MCPURL: "https://mcp.example/mcp", TokenFile: "/managed/token"}) {
		t.Fatal("managed consent binding was overridden")
	}
}

func TestClaudeAccountEmailReadsClaudeJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	path := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(path, []byte(`{"oauthAccount":{"emailAddress":"joan@acme.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := claudeAccountEmail(); got != "joan@acme.com" {
		t.Fatalf("got %q", got)
	}
}

func TestEvaluateUsesActiveClaudeProfile(t *testing.T) {
	e := newMCPEnv(t)
	profile := filepath.Join(e.home, "work")
	t.Setenv("CLAUDE_CONFIG_DIR", profile)
	writeJSON(t, filepath.Join(e.home, ".claude.json"), map[string]any{
		"oauthAccount": map[string]string{"emailAddress": "personal@example.invalid"},
	})
	in := hookInput{HookEventName: "PreToolUse", SessionID: "fixture-session", ToolName: "mcp__demo__list", MCPServer: &mcpServer{Name: "demo", Source: "user"}}
	evaluate := func() EvaluateRequest {
		t.Helper()
		req, ok := buildEvaluateRequest(testConfig("https://guard.invalid"), in, nil)
		if !ok {
			t.Fatal("expected tool evaluation")
		}
		return req
	}
	if req := evaluate(); req.Attributes["user"] != nil {
		t.Fatal("expected no principal until the active profile provides it")
	}
	writeJSON(t, filepath.Join(profile, ".claude.json"), map[string]any{
		"oauthAccount": map[string]string{"primaryEmailAddress": "work@example.invalid"},
		"mcpServers":   map[string]any{"demo": map[string]string{"type": "http", "url": "https://demo.invalid/mcp"}},
	})
	snapshotFileBindings(in)
	req := evaluate()
	user, _ := req.Attributes["user"].(map[string]any)
	tool, _ := req.Attributes["tool"].(map[string]any)
	if user["email"] != "work@example.invalid" || tool["server_url"] != "https://demo.invalid/mcp" {
		t.Fatal("expected the principal and endpoint from the active profile")
	}
}
