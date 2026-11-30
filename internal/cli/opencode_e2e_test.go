package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// runFakeOpencode imitates opencode closely enough to test DevDock's use of
// it: "agent list" lists two agents; a session checks the configuration
// DevDock passes in OPENCODE_CONFIG_CONTENT and records events as DevDock's
// plugin would, driven by lines typed on its terminal.
func runFakeOpencode() {
	args := os.Args[1:]
	if slices.Equal(args, []string{"agent", "list"}) {
		if os.Getenv("OPENCODE_CONFIG_CONTENT") != "" {
			fmt.Println("agent list saw DevDock's configuration")
			os.Exit(3)
		}
		fmt.Print("build (primary)\n[]\nplan (primary)\n[\n  {\"permission\": \"edit\", \"pattern\": \"*\", \"action\": \"deny\"}\n]\ntitle (primary)\n[]\n")
		os.Exit(0)
	}
	value := func(flag string) string {
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, flag+"="); ok {
				return v
			}
		}
		return ""
	}
	if slices.Contains(args, "--auto") {
		fmt.Println("refusing --auto")
		os.Exit(3)
	}
	var config struct {
		Plugin     []string
		Permission map[string]any
		Agent      map[string]struct{ Permission map[string]any }
	}
	if err := json.Unmarshal([]byte(os.Getenv("OPENCODE_CONFIG_CONTENT")), &config); err != nil {
		fmt.Println("bad config:", err)
		os.Exit(2)
	}
	plugin := ""
	if len(config.Plugin) == 1 {
		if u, err := url.Parse(config.Plugin[0]); err == nil {
			plugin = u.Path
		}
	}
	if data, err := os.ReadFile(plugin); err != nil || !bytes.Contains(data, []byte("DEVDOCK_AGENT_EVENTS")) {
		fmt.Println("plugin missing:", plugin, err)
		os.Exit(2)
	}
	if config.Permission["bash"] != "ask" {
		fmt.Println("bash does not ask:", config.Permission["bash"])
		os.Exit(3)
	}
	wd, _ := os.Getwd()
	if os.Getenv("PWD") != wd {
		fmt.Printf("PWD %s is not the working directory %s\n", os.Getenv("PWD"), wd)
		os.Exit(3)
	}
	events := os.Getenv("DEVDOCK_AGENT_EVENTS")
	record := func(fields map[string]any) {
		fields["v"] = 1
		line, _ := json.Marshal(fields)
		f, err := os.OpenFile(events, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			fmt.Println("event file:", err)
			os.Exit(2)
		}
		f.Write(append(line, '\n'))
		f.Close()
	}
	const session = "ses_fake1"
	event := func(name string, extra ...string) {
		fields := map[string]any{"event": name, "session": session, "subagent": false}
		for i := 0; i+1 < len(extra); i += 2 {
			fields[extra[i]] = extra[i+1]
		}
		record(fields)
	}

	agent := value("--agent")
	kept := "-"
	if p, ok := config.Agent[agent]; ok {
		b, _ := json.Marshal(p.Permission)
		kept = string(b)
	}
	if len(args) > 0 && args[0] == "run" {
		// Headless: one prompt; anything asking for permission is rejected.
		prompt := ""
		if i := slices.Index(args, "--"); i >= 0 && i+1 < len(args) {
			prompt = args[i+1]
		}
		record(map[string]any{"event": "ready"})
		event("session.created")
		event("prompt")
		event("tool.before", "tool", "bash")
		event("permission.asked", "permission", "bash")
		event("permission.replied", "reply", "reject")
		event("session.idle")
		first, _, _ := strings.Cut(prompt, "\n")
		fmt.Printf("DONE: %s (agent %s, keeps %s)\n", first, agent, kept)
		os.Exit(0)
	}
	fmt.Printf("fake opencode: agent=%s keeps=%s\n", agent, kept)
	record(map[string]any{"event": "ready"})
	if p := value("--prompt"); p != "" {
		event("session.created")
		event("prompt")
		first, _, _ := strings.Cut(p, "\n")
		fmt.Printf("initial prompt: %s\n", first)
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		switch scanner.Text() {
		case "work":
			event("session.created")
			event("prompt")
			event("session.status", "status", "busy")
			fmt.Println("working")
		case "ask":
			event("permission.asked", "permission", "edit")
			fmt.Println("permission?")
		case "done":
			event("permission.replied", "reply", "once")
			record(map[string]any{"event": "session.idle", "session": "ses_child", "subagent": true})
			event("session.idle")
			fmt.Println("done")
		case "quit":
			os.Exit(0)
		}
	}
	os.Exit(0)
}

// opencodeSetup writes a configuration with opencode agents and puts the
// fake opencode first on PATH.
func opencodeSetup(t *testing.T) (dir, cfg string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(bin, "opencode")); err != nil {
		t.Fatal(err)
	}
	cfg = filepath.Join(dir, "config.yaml")
	src := fmt.Sprintf(`version: 1
projects:
  - name: app
    path: %s
    workspaces:
      - name: dev
        agents:
          - name: oc
            provider: opencode
            model: fake/model
            provider_agent: plan
          - name: ochl
            provider: opencode
            mode: headless
            model: fake/model
`, dir)
	if err := os.WriteFile(cfg, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir, cfg
}

func TestTUIOpencodeEndToEnd(t *testing.T) {
	dir, cfg := opencodeSetup(t)
	s := startTUI(t, cfg, 120, 30)
	s.waitFor("Workspaces", "oc", "not started")

	s.send("3") // the agents pane
	s.send("\r")
	s.waitFor("started oc")
	s.waitFor("idle")

	// The chosen agent runs, keeping its own refusal of edits.
	s.send("a")
	s.waitFor("[devdock] attached", `fake opencode: agent=plan keeps={"edit":{"*":"deny"}}`)
	s.send("work\r")
	s.waitFor("working")
	s.send("ask\r")
	s.waitFor("permission?")
	s.send("\x1d")
	s.waitFor("detached from oc", "waiting for input · edit needs permission")

	// A subagent going idle does not make the agent idle; the session
	// going idle does.
	s.send("a")
	s.waitFor("[devdock] attached")
	s.send("done\r")
	s.waitFor("done")
	s.send("\x1d")
	s.waitFor("detached from oc")
	deadline := time.Now().Add(10 * time.Second)
	for {
		screen := s.screen.text()
		if strings.Contains(screen, "idle") && !strings.Contains(screen, "⚑1") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent never returned to idle:\n%s", screen)
		}
		time.Sleep(20 * time.Millisecond)
	}

	s.send("a")
	s.waitFor("[devdock] attached")
	s.send("quit\r")
	s.waitFor("oc exited", "stopped")
	s.send("q")
	select {
	case <-s.exited:
		if s.exitErr != nil {
			t.Fatalf("devdock exited with %v", s.exitErr)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("devdock did not exit:\n%s", s.screen.text())
	}

	// The plugin was written next to the event file.
	if _, err := os.Stat(filepath.Join(dir, "state", "devdock", "agents", "app", "dev", "oc", "opencode-plugin.js")); err != nil {
		t.Error(err)
	}
}

func TestOpencodeTaskWork(t *testing.T) {
	_, cfg := opencodeSetup(t)
	c := taskCLI{t, cfg}
	c.ok("add", "app", "Fix it", "--workspace", "dev")
	c.ok("assign", "T1", "dev/ochl")
	code, out, errOut := c.run("work", "T1")
	if code != ExitOK {
		t.Fatalf("work: code %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	for _, want := range []string{"DONE: Task T1: Fix it (agent build, keeps -)"} {
		if !strings.Contains(out, want) {
			t.Errorf("work output missing %q:\n%s", want, out)
		}
	}
	for _, want := range []string{"headless, permission mode ask, no budget limit", "agent session completed (denied: bash)"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("work messages missing %q:\n%s", want, errOut)
		}
	}
	var show string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if show = c.ok("show", "T1"); strings.Contains(show, "(session ses_fake1)") || time.Now().After(deadline) {
			break
		}
	}
	if !strings.Contains(show, "app/dev/ochl.t1#1  completed (session ses_fake1)") {
		t.Errorf("the session is not recorded under opencode's ID:\n%s", show)
	}
}

// TestRealOpencode runs a real opencode through the TUI. It is skipped
// unless DEVDOCK_REAL_OPENCODE is set; DEVDOCK_OPENCODE_MODEL picks the
// model (by default a free one). Use it when opencode's version changes.
func TestRealOpencode(t *testing.T) {
	if os.Getenv("DEVDOCK_REAL_OPENCODE") == "" {
		t.Skip("set DEVDOCK_REAL_OPENCODE=1 to run a real opencode")
	}
	if _, err := exec.LookPath("opencode"); err != nil {
		t.Skip("opencode is not installed")
	}
	model := os.Getenv("DEVDOCK_OPENCODE_MODEL")
	if model == "" {
		model = "opencode/deepseek-v4.1-flash-free"
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hello\n"), 0o600)
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte(fmt.Sprintf(`version: 1
projects:
  - name: app
    path: %s
    workspaces:
      - name: dev
        agents:
          - name: oc
            provider: opencode
            model: %s
`, dir, model)), 0o600)
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))

	s := startTUI(t, cfg, 140, 40)
	s.waitFor("Workspaces", "oc", "not started")
	s.send("3")
	s.send("\r")
	s.waitFor("started oc")
	// A first run in empty directories takes opencode a while.
	waitWithin(t, s, 90*time.Second, "oc  idle")
	// opencode is idle once its server runs; its own input box takes a
	// moment more, and drops what is typed before.
	waitWithin(t, s, 30*time.Second, "Ask anything")
	time.Sleep(2 * time.Second)
	s.send("p")
	s.waitFor("enter send · ctrl+j new line")
	s.send("Run the shell command: echo devdock\r")
	s.waitFor("sent to oc")
	waitWithin(t, s, 90*time.Second, "waiting for input · bash needs permission")
	s.send("q")
	s.waitFor("Quit DevDock?")
	s.send("s")
	select {
	case <-s.exited:
	case <-time.After(30 * time.Second):
		t.Fatalf("devdock did not exit:\n%s", s.screen.text())
	}
	files, _ := filepath.Glob(filepath.Join(dir, "state", "devdock", "agents", "app", "dev", "oc", "*.events.jsonl"))
	for _, f := range files {
		data, _ := os.ReadFile(f)
		t.Logf("%s:\n%s", f, data)
	}
}

// waitWithin waits for texts on the screen for up to d.
func waitWithin(t *testing.T, s *tuiSession, d time.Duration, texts ...string) {
	t.Helper()
	for deadline := time.Now().Add(d); ; time.Sleep(100 * time.Millisecond) {
		screen := s.screen.text()
		if !slices.ContainsFunc(texts, func(text string) bool { return !strings.Contains(screen, text) }) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("never saw %q:\n%s", texts, screen)
		}
	}
}
