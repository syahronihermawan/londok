package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentHookRecordsOneLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.events.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, payload := range []string{
		"{\n  \"hook_event_name\": \"Stop\",\n  \"session_id\": \"s\"\n}\n",
		`{"hook_event_name":"PreToolUse","tool_input":{"command":"echo 'a\nb'"}}`,
	} {
		if err := recordHookEvent(strings.NewReader(payload), path); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 2 || lines[0] != `{"hook_event_name":"Stop","session_id":"s"}` || !strings.HasPrefix(lines[1], `{"hook_event_name":"PreToolUse"`) {
		t.Errorf("recorded %q", data)
	}
}

func TestAgentHookRejects(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.events.jsonl")
	os.WriteFile(path, nil, 0o600)
	tests := []struct {
		name, path, payload string
	}{
		{"missing file is not created", filepath.Join(dir, "new.events.jsonl"), `{"a":1}`},
		{"relative path", "s.events.jsonl", `{"a":1}`},
		{"other file name", filepath.Join(dir, "notes.txt"), `{"a":1}`},
		{"invalid JSON", path, `{"a":`},
		{"not an object", path, `[1,2]`},
		{"too large", path, `{"a":"` + strings.Repeat("x", maxHookPayload) + `"}`},
	}
	for _, tt := range tests {
		if err := recordHookEvent(strings.NewReader(tt.payload), tt.path); err == nil {
			t.Errorf("%s: no error", tt.name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "new.events.jsonl")); !os.IsNotExist(err) {
		t.Error("hook created an event file")
	}
	if data, _ := os.ReadFile(path); len(data) != 0 {
		t.Errorf("invalid events recorded: %q", data)
	}
}

func TestAgentHookCommandAlwaysSucceeds(t *testing.T) {
	// A failing hook would disturb the agent; errors only go to stderr.
	code, _, errOut := run(t, "internal", "agent-hook", "--events", "/nonexistent/x.events.jsonl")
	if code != ExitOK || !strings.Contains(errOut, "devdock agent-hook:") {
		t.Errorf("code=%d stderr=%q", code, errOut)
	}
	code, out, _ := run(t, "--help")
	if code != ExitOK || strings.Contains(out, "internal") {
		t.Errorf("internal command should be hidden:\n%s", out)
	}
}
