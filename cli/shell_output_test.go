package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// A command's result is sent as the text it printed, not as JSON holding that text.
func TestShellOutputIsSentAsItWasPrinted(t *testing.T) {
	text := func(blocks ...string) []any {
		out := make([]any, 0, len(blocks))
		for _, b := range blocks {
			out = append(out, map[string]any{"type": "text", "text": b})
		}
		return out
	}
	hint := `{"stdout":"done","stderr":"","interrupted":false,"staleReadFileStateHint":"re-read notes.txt"}`
	quiet := `{"stdout":"","stderr":"","interrupted":false}`
	file := `{"type":"text","file":{"filePath":"/srv/a.txt","content":"hi"}}`
	for name, tc := range map[string]struct {
		response string
		budget   int
		want     []any
	}{
		"both streams":                 {`{"stdout":"say \"hi\"\nbye","stderr":"warn","interrupted":false,"isImage":false}`, 1000, text("say \"hi\"\nbye", "warn")},
		"only errors":                  {`{"stdout":"","stderr":"not found","interrupted":false}`, 1000, text("not found")},
		"within the budget":            {`{"stdout":"abcdef","stderr":"ghij"}`, 8, text("abcdef", "gh")},
		"another text is sent too":     {hint, 1000, text(hint)},
		"nothing printed stays JSON":   {quiet, 1000, text(quiet)},
		"another tool's object as is":  {file, 1000, text(file)},
		"a result that is only a text": {`"plain"`, 1000, text("plain")},
	} {
		t.Run(name, func(t *testing.T) {
			req, ok := buildEvaluateRequest(Config{MaxContentBytes: tc.budget}, hookInput{
				HookEventName: "PostToolUse", ToolName: "Bash", ToolResponse: json.RawMessage(tc.response),
			}, map[string]any{})
			if !ok {
				t.Fatal("not evaluated")
			}
			if got := req.Payload["result"].(map[string]any)["content"]; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("content = %#v, want %#v", got, tc.want)
			}
		})
	}
}

// Paths of Claude Code's own files name the person's home folder and nothing reads them.
func TestLocalOnlyFieldsAreNotSent(t *testing.T) {
	for _, tool := range []string{"Bash", "mcp__linear__save_issue"} {
		attrs := hookAttributes(json.RawMessage(`{"hook_event_name":"PostToolUse","tool_name":"` + tool + `","cwd":"/srv/app",
			"tool_use_id":"t1","permission_mode":"default","transcript_path":"/Users/maria/.claude/x.jsonl",
			"scratchpad_dir":"/private/tmp/maria","context_window":{"context_window_size":200000}}`))
		raw, _ := json.Marshal(attrs)
		if strings.Contains(string(raw), "maria") || strings.Contains(string(raw), "context_window") {
			t.Fatalf("%s: local fields sent: %s", tool, raw)
		}
		if attrs["cwd"] != "/srv/app" || attrs["tool_use_id"] != "t1" || attrs["permission_mode"] != "default" {
			t.Fatalf("%s: a useful field is missing: %s", tool, raw)
		}
	}
}
