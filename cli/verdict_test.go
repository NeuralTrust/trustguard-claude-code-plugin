package main

import (
	"path/filepath"
	"testing"
)

const policyReason = "The command matched a rule of your organization. Change approach."

func reasonFinding(action string, evidence map[string]any) Finding {
	return Finding{
		Source:   FindingSource{Kind: "detector", Plugin: "code_sanitation"},
		Signal:   &FindingSignal{Type: "dangerous_command", Confidence: 1},
		Outcome:  &FindingOutcome{Action: action},
		Evidence: evidence,
	}
}

// hookEvent is a minimal native event that TrustGuard evaluates.
func hookEvent(name string) map[string]any {
	in := map[string]any{"hook_event_name": name, "session_id": "thr_1"}
	switch name {
	case "UserPromptSubmit":
		in["prompt"] = "hello"
	case "PreToolUse":
		in["tool_name"] = "Bash"
		in["tool_input"] = map[string]any{"command": "false"}
	case "PostToolUse":
		in["tool_name"] = "Bash"
		in["tool_response"] = "output"
	}
	return in
}

func TestMonitorSkipsControlsThatDidNotRun(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	notExecuted := reasonFinding("report", map[string]any{"reason": "execution_failed"})
	notExecuted.NotExecuted = true
	srv, _ := stubGuard(t, EvaluateResponse{Status: "report", Findings: []Finding{notExecuted}})
	out := invokeHook(t, testConfig(srv.URL), hookEvent("UserPromptSubmit"))
	if out != (hookOutput{}) {
		t.Fatalf("nothing was flagged, got %+v", out)
	}
}

func TestMonitorTellsTheModelNothing(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	const notice = "TrustGuard flagged (report-only): dangerous command (code_sanitation)"
	for _, tc := range []struct {
		name, event, status string
		reportNotice        *bool
		wantNotice          string
	}{
		{"report on a prompt", "UserPromptSubmit", "report", nil, notice},
		{"report on a prompt with the notice off", "UserPromptSubmit", "report", new(false), ""},
		{"report on a tool call", "PreToolUse", "report", nil, ""},
		{"report on a tool result", "PostToolUse", "report", nil, ""},
		{"allow on a prompt", "UserPromptSubmit", "allow", nil, ""},
		{"allow on a tool call", "PreToolUse", "allow", nil, ""},
		{"allow on a tool result", "PostToolUse", "allow", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := stubGuard(t, EvaluateResponse{Status: tc.status, Findings: []Finding{
				reasonFinding("report", map[string]any{"reason": policyReason}),
			}})
			cfg := testConfig(srv.URL)
			cfg.ReportNotice = tc.reportNotice
			out := invokeHook(t, cfg, hookEvent(tc.event))
			if want := (hookOutput{SystemMessage: tc.wantNotice}); out != want {
				t.Fatalf("output = %+v, want %+v", out, want)
			}
		})
	}
}

func TestEvaluateStampsPluginInfoAndAgent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("TRUSTGUARD_CLAUDE_CODE_SYSTEM_CONFIG", filepath.Join(dir, "missing-system.json"))
	t.Setenv("TRUSTGUARD_CLAUDE_CODE_CONFIG", filepath.Join(dir, "missing-user.json"))
	t.Setenv("TRUSTGUARD_API_KEY", "tgk_test")
	t.Setenv("TRUSTGUARD_BROKER", "off")
	t.Setenv("TRUSTGUARD_TIMEOUT_MS", "")
	for _, tc := range []struct {
		ci   string
		want any
	}{
		{"true", "true"},
		{"TRUE", "true"},
		{"1", "true"},
		{" true ", "true"},
		{"false", nil},
		{"0", nil},
		{"", nil},
		{"not-a-bool", nil},
	} {
		// Claude Code attributes of MCP tools are projected from a fixed list.
		for _, tool := range []string{"Bash", "mcp__fs__read"} {
			t.Run("CI="+tc.ci+"/"+tool, func(t *testing.T) {
				srv, captured := stubGuard(t, EvaluateResponse{Status: "allow"})
				t.Setenv("CI", tc.ci)
				t.Setenv("TRUSTGUARD_DATA_URL", srv.URL)
				in := hookEvent("PreToolUse")
				in["tool_name"] = tool
				in["permission_mode"] = "acceptEdits"
				in["agent_id"] = "a_1"
				in["agent_type"] = "general-purpose"
				_ = invokeHook(t, loadConfig(), in)

				got := hookAttr(t, captured, "claude_code")
				for key, want := range map[string]any{
					"plugin_version":  integrationVersion,
					"ci":              tc.want,
					"permission_mode": "acceptEdits",
					"agent_id":        "a_1",
					"agent_type":      "general-purpose",
				} {
					if got[key] != want {
						t.Errorf("attributes.claude_code.%s = %v, want %v", key, got[key], want)
					}
				}
			})
		}
	}
}
