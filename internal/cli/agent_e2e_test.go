package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// runFakeClaude imitates Claude Code's interactive mode closely enough to
// test agent tracking: it reads hooks from --settings and runs them through a
// shell with JSON payloads shaped like Claude Code's, driven by lines typed
// on its terminal.
func runFakeClaude() {
	args := os.Args[1:]
	value := func(flag string) string {
		if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	for _, a := range args {
		if a == "--dangerously-skip-permissions" || a == "bypassPermissions" || a == "--tmux" {
			fmt.Println("refusing unsafe flag", a)
			os.Exit(3)
		}
	}
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(value("--settings")), &settings); err != nil {
		fmt.Println("bad settings:", err)
		os.Exit(2)
	}
	sessionID := value("--session-id")
	emit := func(event string, extra map[string]any) {
		entries := settings.Hooks[event]
		if len(entries) == 0 || len(entries[0].Hooks) == 0 {
			return
		}
		payload := map[string]any{"hook_event_name": event, "session_id": sessionID, "cwd": "/somewhere"}
		for k, v := range extra {
			payload[k] = v
		}
		body, _ := json.MarshalIndent(payload, "", "  ") // multi-line, as hooks may receive
		cmd := exec.Command("sh", "-c", entries[0].Hooks[0].Command)
		cmd.Stdin = bytes.NewReader(body)
		cmd.Run()
	}

	if slices.Contains(args, "--print") {
		// Headless: one prompt, no terminal, permission prompts denied.
		if value("--permission-prompts") != "none" {
			fmt.Println("headless without --permission-prompts none")
			os.Exit(3)
		}
		prompt := ""
		if i := slices.Index(args, "--"); i >= 0 && i+1 < len(args) {
			prompt = args[i+1]
		}
		emit("SessionStart", map[string]any{"source": "startup"})
		emit("UserPromptSubmit", map[string]any{"prompt": prompt})
		emit("PreToolUse", map[string]any{"tool_name": "Bash"})
		emit("PermissionRequest", map[string]any{"tool_name": "Bash"})
		emit("Stop", nil)
		emit("SessionEnd", map[string]any{"reason": "other"})
		first, _, _ := strings.Cut(prompt, "\n")
		fmt.Printf("DONE: %s (budget %s)\n", first, value("--max-budget-usd"))
		os.Exit(0)
	}
	fmt.Printf("fake claude: permission-mode=%s\n", value("--permission-mode"))
	emit("SessionStart", map[string]any{"source": "startup"})
	if i := slices.Index(args, "--"); i >= 0 && i+1 < len(args) {
		first, _, _ := strings.Cut(args[i+1], "\n")
		fmt.Printf("initial prompt: %s\n", first)
		emit("UserPromptSubmit", map[string]any{"prompt": args[i+1]})
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		switch scanner.Text() {
		case "work":
			emit("UserPromptSubmit", map[string]any{"prompt": "work"})
			emit("PreToolUse", map[string]any{"tool_name": "Bash"})
			fmt.Println("working")
		case "ask":
			emit("PermissionRequest", map[string]any{"tool_name": "Write"})
			fmt.Println("permission?")
		case "done":
			emit("PostToolUse", map[string]any{"tool_name": "Write"})
			emit("PreToolUse", map[string]any{"tool_name": "Bash", "agent_id": "sub-1"})
			emit("Stop", nil)
			fmt.Println("done")
		case "quit":
			emit("SessionEnd", map[string]any{"reason": "prompt_input_exit"})
			os.Exit(0)
		}
	}
	os.Exit(0)
}

func TestTUIAgentEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(bin, "claude")); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "config.yaml")
	src := fmt.Sprintf(`version: 1
projects:
  - name: app
    path: %s
    workspaces:
      - name: dev
        agents:
          - name: claude
            provider: claude
`, dir)
	if err := os.WriteFile(cfg, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	s := startTUI(t, cfg, 120, 30)
	s.waitFor("Workspaces", "claude", "not started")

	s.send("3") // the agents pane
	s.send("\r")
	s.waitFor("started claude")
	s.waitFor("idle")

	// Ask for permission inside the session, then detach: the TUI shows the
	// agent waiting for input, separately from the running process.
	s.send("a")
	s.waitFor("[devdock] attached", "fake claude: permission-mode=manual")
	s.send("ask\r")
	s.waitFor("permission?")
	s.send("\x1d")
	s.waitFor("detached from claude", "running", "waiting for input · Write needs permission", "⚑1")

	// Approve and finish the turn: back to idle. The subagent event does not
	// change the state.
	s.send("a")
	s.waitFor("[devdock] attached")
	s.send("done\r")
	s.waitFor("done")
	s.send("\x1d")
	s.waitFor("detached from claude")
	deadline := time.Now().Add(10 * time.Second)
	for {
		screen := s.screen.text()
		if bytes.Contains([]byte(screen), []byte("idle")) && !bytes.Contains([]byte(screen), []byte("⚑1")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent never returned to idle:\n%s", screen)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// End the session from inside.
	s.send("a")
	s.waitFor("[devdock] attached")
	s.send("quit\r")
	s.waitFor("claude exited", "stopped") // the agent's state; its process exited cleanly

	s.send("q")
	select {
	case <-s.exited:
		if s.exitErr != nil {
			t.Fatalf("devdock exited with %v", s.exitErr)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("devdock did not exit:\n%s", s.screen.text())
	}

	// The session's events were recorded through the hook command.
	files, _ := filepath.Glob(filepath.Join(dir, "state", "devdock", "agents", "app", "dev", "claude", "*.events.jsonl"))
	if len(files) != 1 {
		t.Fatalf("event files = %v", files)
	}
	data, _ := os.ReadFile(files[0])
	if n := bytes.Count(data, []byte("\n")); n != 6 {
		t.Errorf("recorded %d events, want 6:\n%s", n, data)
	}
}

func TestTUITaskWorkEndToEnd(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.Mkdir(bin, 0o755)
	if err := os.Symlink(exe, filepath.Join(bin, "claude")); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte(fmt.Sprintf(`version: 1
projects:
  - name: app
    path: %s
    workspaces:
      - name: dev
        agents:
          - name: claude
            provider: claude
`, dir)), 0o600)
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	c := taskCLI{t, cfg}
	c.ok("add", "app", "Add login", "--workspace", "dev", "--criterion", "reviewed")
	c.ok("assign", "T1", "dev/claude")

	s := startTUI(t, cfg, 120, 32)
	s.waitFor("Workspaces")
	s.send("t")
	s.waitFor("Tasks (1)", "T1", "assigned to dev/claude")
	s.send("w")
	s.waitFor("Start dev/claude on T1?", "Task T1: Add login")
	s.send("y")
	s.waitFor("started dev/claude for T1", "in_progress")

	// The agent received the task as its first prompt.
	s.send("t")
	s.waitFor("Workspaces")
	s.send("3")
	s.send("a")
	s.waitFor("[devdock] attached", "initial prompt: Task T1: Add login")
	s.send("quit\r")
	s.waitFor("claude exited")
	s.send("q")
	select {
	case <-s.exited:
	case <-time.After(20 * time.Second):
		t.Fatalf("devdock did not exit:\n%s", s.screen.text())
	}

	// A later CLI invocation sees the state change and the linked session,
	// which the daemon records once it sees the session end.
	var out string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if out = c.ok("show", "T1"); strings.Contains(out, "app/dev/claude.t1#1  stopped") || time.Now().After(deadline) {
			break
		}
	}
	for _, want := range []string{"State:     in_progress", "agent_started: app/dev/claude.t1#1", "assigned → in_progress: agent started", "Agent sessions:", "app/dev/claude.t1#1  stopped"} {
		if !strings.Contains(out, want) {
			t.Errorf("show missing %q:\n%s", want, out)
		}
	}
}
