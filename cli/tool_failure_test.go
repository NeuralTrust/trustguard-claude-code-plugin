package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// failedTool is a PostToolUseFailure event as Claude Code 2.1.332 sends it, with
// the ids and paths replaced. fields are the ones that change with the tool.
func failedTool(t *testing.T, fields string) map[string]any {
	t.Helper()
	const common = `{"session_id":"thr_1","transcript_path":"/tmp/demo/t.jsonl","cwd":"/tmp/demo","prompt_id":"p_1","permission_mode":"default","hook_event_name":"PostToolUseFailure","agent_id":"a_1","tool_use_id":"toolu_1","is_interrupt":false,"duration_ms":16,`
	var in map[string]any
	if err := json.Unmarshal([]byte(common+fields+"}"), &in); err != nil {
		t.Fatal(err)
	}
	return in
}

const failedBash = `"tool_name":"Bash","tool_input":{"command":"echo out; echo err >&2; exit 3","description":"x"},"error":"Exit code 3\nout\nerr"`

func TestToolFailureIsSentAsErrorResult(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	for _, tc := range []struct {
		name, fields string
		wantTool     map[string]any
		wantText     string
	}{
		{"shell command", failedBash, map[string]any{"name": "Bash"}, "Exit code 3\nout\nerr"},
		{"native tool", `"tool_name":"Read","tool_input":{"file_path":"/tmp/demo/missing.txt"},"error":"File does not exist. Note: your current working directory is /tmp/demo."`,
			map[string]any{"name": "Read"}, "File does not exist. Note: your current working directory is /tmp/demo."},
		{"MCP tool", `"tool_name":"mcp__demo__iserror","tool_input":{},"mcp_server":{"name":"demo","source":"dynamic"},"error":"upstream 503: service unavailable"`,
			map[string]any{"name": "iserror", "server": "demo"}, "upstream 503: service unavailable"},
		{"no text", `"tool_name":"Bash","tool_input":{"command":"x"},"error":""`, map[string]any{"name": "Bash"}, ""},
		{"blank text", `"tool_name":"Bash","tool_input":{"command":"x"},"error":" \n"`, map[string]any{"name": "Bash"}, " \n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, captured := stubGuard(t, EvaluateResponse{Status: "allow"})
			if got := rawHookOutput(t, testConfig(srv.URL), failedTool(t, tc.fields)); got != "{}" {
				t.Fatalf("output = %s, want {}", got)
			}
			got := *captured
			if got["direction"] != "output" || got["protocol"] != "mcp" || got["session_id"] != "thr_1" {
				t.Fatalf("unexpected envelope: %v", got)
			}
			wantResult := map[string]any{
				"content": []any{map[string]any{"type": "text", "text": tc.wantText}},
				"isError": true,
			}
			if result := got["payload"].(map[string]any)["result"]; !reflect.DeepEqual(result, wantResult) {
				t.Fatalf("result = %v, want %v", result, wantResult)
			}
			if tool := hookAttr(t, captured, "tool"); !reflect.DeepEqual(tool, tc.wantTool) {
				t.Fatalf("attributes.tool = %v, want %v", tool, tc.wantTool)
			}
			cc := hookAttr(t, captured, "claude_code")
			if cc["hook_event_name"] != "PostToolUseFailure" || cc["tool_use_id"] != "toolu_1" || cc["agent_id"] != "a_1" {
				t.Fatalf("attributes.claude_code must identify the call, got %v", cc)
			}
			for _, field := range []string{"error", "tool_input"} {
				if _, ok := cc[field]; ok {
					t.Fatalf("attributes.claude_code must not carry %s, got %v", field, cc)
				}
			}
		})
	}
}

func TestToolFailureTextIsClipped(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	srv, captured := stubGuard(t, EvaluateResponse{Status: "allow"})
	cfg := testConfig(srv.URL)
	cfg.MaxContentBytes = 4
	in := failedTool(t, failedBash)
	in["error"] = "abcñd"
	_ = invokeHook(t, cfg, in)
	block := sentContent(t, *captured)[0].(map[string]any)
	if block["text"] != "abc" {
		t.Fatalf("text = %q, want it cut at a rune within the limit", block["text"])
	}
}

func TestInterruptedToolIsNotSent(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	srv, captured := stubGuard(t, blockResponse("secret", "dlp"))
	in := failedTool(t, failedBash)
	in["is_interrupt"] = true
	if got := rawHookOutput(t, testConfig(srv.URL), in); got != "{}" || len(*captured) != 0 {
		t.Fatalf("output = %s, request = %v, want neither", got, *captured)
	}
}

// A result that cannot be sent whole goes as one text block and keeps isError.
func TestToolResultFallbackKeepsIsError(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	const content = `{"content":[{"type":"text","text":"a"}],"_meta":{},"isError":`
	for _, tc := range []struct {
		name, tool, response string
		maxBytes             int
		want                 any
	}{
		{"failed", "mcp__echo__echo", content + `true}`, 0, true},
		{"failed and over the limit", "mcp__echo__echo", content + `true}`, 20, true},
		{"not failed", "mcp__echo__echo", content + `false}`, 0, nil},
		{"not a boolean", "mcp__echo__echo", content + `"true"}`, 0, nil},
		{"no signal", "mcp__echo__echo", `[{"type":"image"}]`, 0, nil},
		{"native tool", "Bash", content + `true}`, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, sent := sendToolResult(t, tc.maxBytes, tc.tool, tc.response)
			if !sent {
				t.Fatal("no evaluate sent")
			}
			result := got["payload"].(map[string]any)["result"].(map[string]any)
			if result["isError"] != tc.want {
				t.Fatalf("isError = %v, want %v", result["isError"], tc.want)
			}
			block := sentContent(t, got)[0].(map[string]any)
			if block["text"] != clip(tc.response, budgetOf(tc.maxBytes)) {
				t.Fatalf("text = %v, want the response up to the limit", block["text"])
			}
		})
	}
}

// Turning tool results off must also keep failed ones on the machine.
func TestToolFailureFollowsPostToolUseSwitch(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	for _, tc := range []struct {
		name   string
		events map[string]bool
		sent   bool
	}{
		{"default", nil, true},
		{"another event off", map[string]bool{"PreToolUse": false}, true},
		{"results off", map[string]bool{"PostToolUse": false}, false},
		{"only failures off", map[string]bool{"PostToolUseFailure": false}, false},
		{"only failures on", map[string]bool{"PostToolUse": false, "PostToolUseFailure": true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, captured := stubGuard(t, EvaluateResponse{Status: "allow"})
			cfg := testConfig(srv.URL)
			cfg.Events = tc.events
			_ = invokeHook(t, cfg, failedTool(t, failedBash))
			if sent := len(*captured) != 0; sent != tc.sent {
				t.Fatalf("sent = %v, want %v", sent, tc.sent)
			}
		})
	}
}

func TestResultsOffLeavesOtherEventsOn(t *testing.T) {
	cfg := Config{Events: map[string]bool{"PostToolUse": false}}
	for _, event := range []string{"UserPromptSubmit", "PreToolUse", "SessionStart"} {
		if !cfg.eventEnabled(event) {
			t.Errorf("%s is off, want on", event)
		}
	}
}

func TestToolFailureVerdict(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	for _, tc := range []struct{ status, want string }{
		{"allow", `{}`},
		{"report", `{}`},
		{"ask", `{}`},
		{"transform", `{"hookSpecificOutput":{"hookEventName":"PostToolUseFailure","additionalContext":"TrustGuard detected sensitive data: dangerous command (code_sanitation)\n` + untrustedGuidance + `"}}`},
		{"block", `{"hookSpecificOutput":{"hookEventName":"PostToolUseFailure","additionalContext":"TrustGuard blocked this tool result: the rule matched the result.\n` + untrustedGuidance + `"}}`},
	} {
		t.Run(tc.status, func(t *testing.T) {
			srv, _ := stubGuard(t, EvaluateResponse{Status: tc.status, Findings: []Finding{
				reasonFinding(tc.status, map[string]any{"public_reason": "the rule matched the result."}),
			}})
			if got := rawHookOutput(t, testConfig(srv.URL), failedTool(t, failedBash)); got != tc.want {
				t.Fatalf("output = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestToolFailureWithFailModeClosed(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	cfg := testConfig(srv.URL)
	cfg.FailMode = "closed"
	const want = `{"hookSpecificOutput":{"hookEventName":"PostToolUseFailure","additionalContext":"TrustGuard is unreachable and fail_mode is closed; action denied.\n` + untrustedGuidance + `"}}`
	if got := rawHookOutput(t, cfg, failedTool(t, failedBash)); got != want {
		t.Fatalf("output = %s, want %s", got, want)
	}
}

// Claude Code rejects a whole hooks file that names an event it does not know, and
// then runs none of its hooks. PostToolUseFailure exists since 2.0.56, so it has a
// file of its own: older versions lose only that one and still block.
func TestPluginHookFiles(t *testing.T) {
	root := filepath.Join("..", "trustguard")
	var plugin struct {
		Hooks string `json:"hooks"`
	}
	loadManifest(t, filepath.Join(root, ".claude-plugin", "plugin.json"), &plugin)
	if plugin.Hooks != "./hooks/tool-failure.json" {
		t.Fatalf("plugin.json hooks = %q, want the tool failure file only: hooks.json loads on its own", plugin.Hooks)
	}
	type hookFile struct {
		Hooks map[string]any `json:"hooks"`
	}
	var base, failure hookFile
	loadManifest(t, filepath.Join(root, "hooks", "hooks.json"), &base)
	loadManifest(t, filepath.Join(root, plugin.Hooks), &failure)

	want := []string{"PostToolUse", "PreToolUse", "SessionStart", "UserPromptSubmit"}
	if got := slices.Sorted(maps.Keys(base.Hooks)); !slices.Equal(got, want) {
		t.Fatalf("hooks.json events = %v, want %v: put newer events in another file", got, want)
	}
	if want := map[string]any{"PostToolUseFailure": base.Hooks["PostToolUse"]}; !reflect.DeepEqual(failure.Hooks, want) {
		t.Fatalf("tool-failure.json hooks = %v, want %v", failure.Hooks, want)
	}
}

func loadManifest(t *testing.T, path string, out any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}
