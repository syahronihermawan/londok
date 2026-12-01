package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/domain"
)

func TestSanitize(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                         "plain",
		"\x1b[32mok\x1b[0m":             "\x1b[32mok\x1b[0m\x1b[0m",
		"\x1b[2J\x1b[Hcleared":          "cleared",
		"\x1b]0;title\x07after":         "after",
		"\x1b]8;;http://x\x1b\\link":    "link",
		"10%\r50%\r100% done":           "100% done",
		"GET /\r\x07":                   "GET /",
		"a\tb\x00\x7f":                  "a    b",
		"\x1b[1;38;2;255;0;0mred\x1b[K": "\x1b[1;38;2;255;0;0mred\x1b[0m",
		"unterminated \x1b[31":          "unterminated ",
	} {
		if got := sanitize(in); got != want {
			t.Errorf("sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOutputView(t *testing.T) {
	logs := []logLine{
		newLogLine(domain.LogLine{Text: "\x1b[36mGET /api\x1b[0m 200"}),
		newLogLine(domain.LogLine{Text: "boom: api failed", Stream: domain.StreamStderr}),
		newLogLine(domain.LogLine{Text: "an extremely long line that has to be wrapped somewhere"}),
	}
	lines := outputView{}.lines(logs, 20)
	if len(lines) != 3 || !strings.Contains(lines[0], "\x1b[36m") || !strings.HasPrefix(ansi.Strip(lines[1]), "▌boom") ||
		ansi.Strip(lines[2]) != " an extremely long …" {
		t.Errorf("lines = %q", lines)
	}
	filtered := outputView{filter: "API"}.lines(logs, 40)
	if len(filtered) != 2 || ansi.Strip(filtered[0]) != " GET /api 200" {
		t.Errorf("filtered = %q", filtered)
	}
	wrapped := outputView{wrap: true}.lines(logs[2:], 20)
	if len(wrapped) < 3 {
		t.Errorf("wrapped = %q", wrapped)
	}
	for _, l := range wrapped {
		if lipgloss.Width(l) > 20 {
			t.Errorf("wrapped line too wide: %q", l)
		}
	}
}

func TestBrailleGraph(t *testing.T) {
	rows := brailleGraph([]float64{0, 100, 50, 25}, 100, 3, 1)
	// Right-aligned: an empty character, then 0|100, then 50|25.
	if len(rows) != 1 || rows[0] != "⠀⢸⣄" {
		t.Errorf("graph = %q", rows)
	}
	two := brailleGraph([]float64{100, 100}, 100, 1, 2)
	if two[0] != "⣿" || two[1] != "⣿" {
		t.Errorf("full graph = %q", two)
	}
	if g := brailleGraph(nil, 0, 2, 1); g[0] != "⠀⠀" {
		t.Errorf("empty = %q", g)
	}
}

func TestPaneHeights(t *testing.T) {
	m := newTestModel(t, &fakeService{})
	for _, size := range [][2]int{{120, 40}, {80, 24}, {60, 15}, {50, 12}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		g := m.geometry()
		sum := 0
		for _, h := range g.heights {
			sum += h
		}
		if sum != g.bodyH {
			t.Errorf("%v: heights %v sum to %d, want %d", size, g.heights, sum, g.bodyH)
		}
		view := m.render()
		if n := len(strings.Split(view, "\n")); n != size[1] {
			t.Errorf("%v: %d lines", size, n)
		}
		for _, l := range strings.Split(view, "\n") {
			if lipgloss.Width(l) > size[0] {
				t.Errorf("%v: line too wide: %q", size, ansi.Strip(l))
			}
		}
	}
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 15})
	if g := m.geometry(); g.heights[paneTasks] != 0 || g.heights[paneAgents] == 0 {
		t.Errorf("short screen: %v", g.heights)
	}
	press(m, char('4'))
	if m.focus == paneTasks || !strings.Contains(m.message, "taller") {
		t.Errorf("focused a hidden pane: %d %q", m.focus, m.message)
	}
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 11})
	if g := m.geometry(); g.heights[paneAgents] != 0 {
		t.Errorf("very short screen: %v", g.heights)
	}
}

func TestPanesAndSubject(t *testing.T) {
	web := running("lib", "dev", "watch", 1, domain.ModeManaged)
	claude := running("lib", "dev", "claude", 1, domain.ModeInteractive)
	svc := &fakeService{statuses: []domain.ProcessStatus{web, claude}, logs: map[domain.ProcessID][]domain.LogLine{
		web.ID: {{Text: "watching files"}}, claude.ID: {{Text: "claude says hi"}},
	}}
	m := newTestModel(t, svc)
	press(m, keyDown, keyDown) // lib/dev
	press(m, char('2'))
	if view := ansi.Strip(m.render()); !strings.Contains(view, "watching files") {
		t.Errorf("processes subject:\n%s", view)
	}
	press(m, char('3'))
	if view := ansi.Strip(m.render()); !strings.Contains(view, "claude says hi") || strings.Contains(view, "watching files") {
		t.Errorf("agents subject:\n%s", view)
	}
	// Going back to the projects keeps showing the agent.
	press(m, char('1'))
	if view := ansi.Strip(m.render()); !strings.Contains(view, "claude says hi") {
		t.Errorf("subject lost:\n%s", view)
	}
	// tab cycles forward through the panes, shift+tab back.
	press(m, keyTab)
	if m.focus != paneProcesses {
		t.Errorf("tab: focus %d", m.focus)
	}
	press(m, tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}, tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if m.focus != paneTasks {
		t.Errorf("shift+tab wraps: focus %d", m.focus)
	}
}

func TestCollapseProjects(t *testing.T) {
	m := newTestModel(t, &fakeService{})
	press(m, keyFor("left")) // fold app
	if len(m.rows) != 2 || !m.rows[0].collapsed {
		t.Fatalf("rows = %+v", m.rows)
	}
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "▸ app") || !strings.Contains(view, "2 workspaces") || !strings.Contains(view, "▾ lib") {
		t.Errorf("folded:\n%s", view)
	}
	press(m, char('s'))
	if !strings.Contains(m.message, "expand app") {
		t.Errorf("start on a folded project: %q", m.message)
	}
	press(m, keyEnter) // unfold
	if len(m.rows) != 3 || m.rows[0].collapsed || m.focus != paneWorkspaces {
		t.Errorf("unfolded: %+v focus %d", m.rows, m.focus)
	}
	press(m, keyFor("left"), keyFor("right"))
	if len(m.rows) != 3 {
		t.Errorf("right should unfold: %+v", m.rows)
	}
}

func TestTasksPane(t *testing.T) {
	m := taskModel(t, &fakeTasks{list: sampleTasks()})
	press(m, char('t')) // back to workspaces
	press(m, char('4'))
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "[4] Tasks") || !strings.Contains(view, "T1") {
		t.Fatalf("tasks pane:\n%s", view)
	}
	for _, task := range m.projectTasks() {
		if task.State.Closed() || task.Project != "app" {
			t.Errorf("listed %+v", task)
		}
	}
	press(m, keyDown)
	want := m.projectTasks()[m.taskPaneCursor].ID
	press(m, keyEnter)
	if m.view != viewTasks || m.taskList[m.taskCursor].ID != want {
		t.Errorf("enter opened view %d at %s, want %s", m.view, m.taskList[m.taskCursor].ID, want)
	}
}

func TestZoomFilterAndInfo(t *testing.T) {
	web := running("app", "dev", "web", 1, domain.ModeManaged)
	svc := &fakeService{statuses: []domain.ProcessStatus{web}, logs: map[domain.ProcessID][]domain.LogLine{web.ID: {
		{Text: "GET /health 200"}, {Text: "POST /login 500"}, {Text: "GET /api 200"},
	}}}
	m := newTestModel(t, svc)
	press(m, keyTab)
	press(m, char('z'))
	if view := ansi.Strip(m.render()); strings.Contains(view, "[1] Projects") || !strings.Contains(view, "POST /login 500") {
		t.Errorf("zoomed:\n%s", view)
	}
	press(m, char('/'))
	typeInto(m, "get")
	if !strings.Contains(ansi.Strip(m.render()), "/get") {
		t.Error("search input not shown")
	}
	press(m, keyEnter)
	view := ansi.Strip(m.render())
	if strings.Contains(view, "POST /login") || !strings.Contains(view, `filter "get": 2 lines`) {
		t.Errorf("filtered:\n%s", view)
	}
	press(m, keyFor("esc"))
	if m.cell().out.filter != "" || m.zoom {
		t.Error("esc should clear the filter and zoom")
	}
	press(m, char('i'))
	view = ansi.Strip(m.render())
	for _, want := range []string{"Command", "Mode", "managed", "Run", "pid 4001", "CPU and memory are shown on Linux"} {
		if !strings.Contains(view, want) {
			t.Errorf("info missing %q:\n%s", want, view)
		}
	}
	// Zoomed, the tabs are not shown: the status line says it is Info.
	press(m, char('z'))
	if lines := strings.Split(ansi.Strip(m.render()), "\n"); !strings.Contains(lines[len(lines)-1], "· Info (i: output)") {
		t.Errorf("zoomed info, status line: %q", lines[len(lines)-1])
	}
	press(m, char('z'))
	m.sampler = fakeSampler{}
	m.recordUsage(usageMsg{usage: map[domain.ProcessID]domain.ResourceUsage{web.ID: {CPUPercent: 42, MemoryBytes: 150 << 20}}})
	view = ansi.Strip(m.render())
	if !strings.Contains(view, "CPU  42.0%") || !strings.Contains(view, "MEM 150 MiB") {
		t.Errorf("graphs:\n%s", view)
	}
	m.recordUsage(usageMsg{})
	if m.sampleErr == "" || m.sampleUsage() != nil {
		t.Error("a failing sampler should stop sampling")
	}
}

type fakeSampler struct{}

func (fakeSampler) Sample([]int) (map[int]domain.ResourceUsage, error) { return nil, nil }

func TestHeaderAndGit(t *testing.T) {
	code := 1
	svc := &fakeService{statuses: []domain.ProcessStatus{
		running("app", "dev", "web", 1, domain.ModeManaged),
		{ID: "app/dev/shell#1", Project: "app", Workspace: "dev", Process: "shell", Run: 1, State: domain.StateFailed, ExitCode: &code},
	}}
	m := newTestModel(t, svc)
	m.now = func() time.Time { return time.Now() }
	m.Update(gitMsg{status: map[string]gitStatus{"app": {"main", 3}, "lib": {"dev", 0}}})
	view := ansi.Strip(m.render())
	for _, want := range []string{"◆ londok", "Workspaces", "app / dev", "● 1 running", "✗ 1 failed", "▾ app  main ✱3", "▾ lib  dev ✓", "exit 1"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
	m.gitInfo = func(_ context.Context, dir string) (string, int, error) { return "feature", 0, nil }
	m.Update(run(t, m, m.refreshGit()))
	if m.git["app"].branch != "feature" {
		t.Errorf("git = %+v", m.git)
	}
}

func TestTheme(t *testing.T) {
	m := newTestModel(t, &fakeService{})
	t.Cleanup(func() { applyTheme(true) })
	m.Update(tea.BackgroundColorMsg{Color: lipgloss.Color("#ffffff")})
	if colorAccent != lightPalette.accent {
		t.Error("a light background should select the light palette")
	}
	m.Update(tea.BackgroundColorMsg{Color: lipgloss.Color("#000000")})
	if colorAccent != darkPalette.accent {
		t.Error("a dark background should select the dark palette")
	}
}

// The status line shows a message for a while, then the keys again; m
// still shows the message.
func TestStatusLine(t *testing.T) {
	web := running("app", "dev", "web", 1, domain.ModeManaged)
	m := newTestModel(t, &fakeService{statuses: []domain.ProcessStatus{web}})
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	press(m, keyTab)
	last := func() string {
		lines := strings.Split(ansi.Strip(m.render()), "\n")
		if len(lines) != m.height {
			t.Fatalf("%d lines on a %d-line screen", len(lines), m.height)
		}
		return lines[len(lines)-1]
	}
	if got := last(); !strings.Contains(got, "enter start/type") {
		t.Errorf("keys: %q", got)
	}
	m.setMessage("saved web", false)
	if got := last(); !strings.Contains(got, "saved web") || strings.Contains(got, "enter start/type") {
		t.Errorf("message: %q", got)
	}
	now = now.Add(messageShown)
	if got := last(); !strings.Contains(got, "enter start/type") || m.message != "saved web" {
		t.Errorf("after %v: %q, message %q", messageShown, got, m.message)
	}
}

// Zoomed, the cell takes the whole screen but the status line, without a
// header or a border; the status line says what it shows and what waits.
func TestZoomFillsTheScreen(t *testing.T) {
	shell := running("app", "dev", "shell", 2, domain.ModeInteractive)
	svc := &fakeService{
		statuses: []domain.ProcessStatus{shell},
		screens:  map[domain.ProcessID][]string{shell.ID: {"top row", "second row"}},
		agents: []domain.AgentStatus{{ID: "lib/dev/claude#1", Project: "lib", Workspace: "dev", Agent: "claude",
			State: domain.AgentWaitingForInput, Detail: "Bash needs permission"}},
	}
	m := newTestModel(t, svc) // 120x40
	m.Update(agentTickMsg{})
	press(m, keyTab, keyDown, char('z'))
	m.Update(screenTickMsg{})
	if want := string(shell.ID) + " 120x39"; svc.resized[len(svc.resized)-1] != want {
		t.Errorf("resized = %q, want %q last", svc.resized, want)
	}
	lines := strings.Split(ansi.Strip(m.render()), "\n")
	if len(lines) != 40 || !strings.HasPrefix(lines[0], "top row") || !strings.HasPrefix(lines[1], "second row") {
		t.Fatalf("zoomed view:\n%s", strings.Join(lines, "\n"))
	}
	if view := strings.Join(lines, "\n"); strings.Contains(view, "Workspaces") || strings.ContainsAny(view, "╭╰│") {
		t.Errorf("header or border shown:\n%s", view)
	}
	status := lines[39]
	for _, want := range []string{"shell · run 2", "⚑ 1 waiting", "z unzoom"} {
		if !strings.Contains(status, want) {
			t.Errorf("status line missing %q: %q", want, status)
		}
	}

	// The screen starts at the top left corner: no tabs to click there.
	if x, y, ok := m.screenCell(5, 3); !ok || x != 5 || y != 3 {
		t.Errorf("screenCell(5, 3) = %d, %d, %v", x, y, ok)
	}
	m.Update(click(30, 0))
	if m.view != viewWorkspaces || m.typing != shell.ID {
		t.Errorf("click on the top row: view %d, typing %q", m.view, m.typing)
	}
	if status := ansi.Strip(m.render()); !strings.Contains(status, "TYPING into shell") {
		t.Errorf("typing not shown:\n%s", status)
	}
}
