package tui

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// Sampler measures the CPU and memory use of process groups, keyed by
// their leader's PID.
type Sampler interface {
	Sample(groups []int) (map[int]domain.ResourceUsage, error)
}

// GitInfo reports a directory's branch and how many files have changes. An
// error means it is not in a repository, or Git is unavailable.
type GitInfo func(ctx context.Context, dir string) (branch string, changes int, err error)

type gitStatus struct {
	branch  string
	changes int
}

// historyLen is how many measurements a graph keeps: two minutes at one
// a second.
const historyLen = 120

type usageHistory struct {
	cpu, mem []float64
}

func (h *usageHistory) add(u domain.ResourceUsage) {
	if u.CPUPercent >= 0 {
		h.cpu = appendCapped(h.cpu, u.CPUPercent)
	}
	h.mem = appendCapped(h.mem, float64(u.MemoryBytes))
}

func appendCapped(s []float64, v float64) []float64 {
	s = append(s, v)
	if len(s) > historyLen {
		s = s[len(s)-historyLen:]
	}
	return s
}

type (
	usageMsg struct {
		usage map[domain.ProcessID]domain.ResourceUsage
	}
	gitMsg struct{ status map[string]gitStatus }
)

// sampleUsage measures the running processes.
func (m *model) sampleUsage() tea.Cmd {
	if m.sampler == nil || m.sampleErr != "" {
		return nil
	}
	byPID := map[int]domain.ProcessID{}
	for _, st := range m.statuses {
		if !st.State.Terminal() && st.PID > 0 {
			byPID[st.PID] = st.ID
		}
	}
	if len(byPID) == 0 {
		return nil
	}
	sampler := m.sampler
	return func() tea.Msg {
		got, err := sampler.Sample(slices.Collect(maps.Keys(byPID)))
		if err != nil {
			return usageMsg{usage: nil}
		}
		out := map[domain.ProcessID]domain.ResourceUsage{}
		for pid, u := range got {
			out[byPID[pid]] = u
		}
		return usageMsg{usage: out}
	}
}

func (m *model) recordUsage(msg usageMsg) {
	if msg.usage == nil {
		m.sampleErr = "resource usage is not available here"
		return
	}
	for id, u := range msg.usage {
		h := m.usage[id]
		if h == nil {
			h = &usageHistory{}
			m.usage[id] = h
		}
		h.add(u)
	}
	for id := range m.usage {
		if st, ok := m.procByID[id]; !ok || st.State.Terminal() {
			delete(m.usage, id)
		}
	}
}

// refreshGit reads every project's branch and changes.
func (m *model) refreshGit() tea.Cmd {
	if m.gitInfo == nil {
		return nil
	}
	ctx, info := m.ctx, m.gitInfo
	dirs := map[string]string{}
	for _, p := range m.projects {
		dirs[p.Name] = p.RootPath
	}
	return func() tea.Msg {
		out := map[string]gitStatus{}
		for name, dir := range dirs {
			if branch, changes, err := info(ctx, dir); err == nil {
				out[name] = gitStatus{branch: branch, changes: changes}
			}
		}
		return gitMsg{status: out}
	}
}

// envSummary names an env's variables; their values are not shown.
func envSummary(env map[string]string) string {
	if len(env) == 0 {
		return "none"
	}
	return strings.Join(slices.Sorted(maps.Keys(env)), ", ") + faint.Render(" (values hidden)")
}

// infoLines describes the selected process or agent: its definition, its
// latest run, and its resource use.
func (m *model) infoLines(width int) []string {
	row, e, st, started := m.selectedProcess()
	label := func(k, v string) string { return " " + faint.Render(fmt.Sprintf("%-12s", k)) + v }
	var lines []string
	if e.Agent {
		def, _ := row.workspace.Agent(e.Name)
		provider := def.Provider
		if def.ProviderAgent != "" {
			provider += " " + def.ProviderAgent
		}
		lines = append(lines,
			label("Agent", provider+" · "+string(def.Mode)),
			label("Permissions", orNone(def.PermissionMode, "provider default")),
			label("Model", orNone(def.Model, "provider default")),
			label("Tools", orNone(strings.Join(def.AllowedTools, ", "), "none allowed in advance")),
			label("Working dir", def.WorkingDir),
			label("Env", envSummary(def.Env)),
		)
		if def.MaxBudgetUSD > 0 {
			lines = append(lines, label("Budget", fmt.Sprintf("$%g per session", def.MaxBudgetUSD)))
		}
		if a, ok := m.agents[defKey(row.project.Name, row.workspace.Name, e.Name)]; ok {
			state, c := agentLook(a.State)
			lines = append(lines, "", label("Session", lipgloss.NewStyle().Foreground(c).Render(state)+faint.Render(" · "+string(a.ID))))
			if a.Detail != "" {
				lines = append(lines, label("Detail", a.Detail))
			}
			if a.TaskID != 0 {
				lines = append(lines, label("Task", a.TaskID.String()))
			}
			if len(a.Denied) > 0 {
				lines = append(lines, label("Denied", strings.Join(a.Denied, ", ")))
			}
		}
	} else {
		def, _ := processDef(row.workspace, e.Name)
		color := "on"
		if def.NoColor {
			color = "off"
		}
		lines = append(lines,
			label("Command", app.JoinCommand(append([]string{def.Executable}, def.Args...))),
			label("Mode", fmt.Sprintf("%s · auto start %s · color %s", def.Mode, yesNo(def.AutoStart), color)),
			label("Working dir", def.WorkingDir),
			label("Env", envSummary(def.Env)),
		)
		if len(def.DependsOn) > 0 {
			lines = append(lines, label("Depends on", strings.Join(def.DependsOn, ", ")))
		}
		if !def.Ready.IsZero() {
			lines = append(lines, label("Ready when", fmt.Sprintf("%s (within %s)", def.Ready, def.Ready.Wait())))
		}
		if def.Restart != domain.RestartNever {
			lines = append(lines, label("Restart", string(def.Restart)))
		}
		rt := m.runtime[defKey(row.project.Name, row.workspace.Name, e.Name)]
		if rt.Reason != "" || rt.Restarts > 0 {
			status := rt.Reason
			if rt.Restarts > 0 {
				status = strings.TrimPrefix(fmt.Sprintf("%s · %d restarts", status, rt.Restarts), " · ")
			}
			lines = append(lines, label("Status", status))
		}
	}
	if !started {
		return append(lines, "", label("Run", faint.Render("not started")))
	}
	symbol, state, c := stateLook(st, started)
	run := lipgloss.NewStyle().Foreground(c).Render(symbol+" "+state) + faint.Render(fmt.Sprintf(" · run %d", st.Run))
	if !st.State.Terminal() {
		run += faint.Render(fmt.Sprintf(" · pid %d", st.PID))
		if !st.StartedAt.IsZero() {
			run += faint.Render(" · up " + formatAge(m.now().Sub(st.StartedAt)))
		}
	} else {
		run += faint.Render(" · " + m.processDetail(st, started))
	}
	lines = append(lines, "", label("Run", run))
	if st.LogPath != "" {
		lines = append(lines, label("Log", st.LogPath))
	}
	if st.State.Terminal() {
		return lines
	}
	lines = append(lines, "")
	h := m.usage[st.ID]
	switch {
	case m.sampler == nil || m.sampleErr != "":
		return append(lines, faint.Render(" CPU and memory are shown on Linux."))
	case h == nil || len(h.mem) == 0:
		return append(lines, faint.Render(" Measuring CPU and memory…"))
	}
	graphW := max(width-16, 10)
	cpuNow := 0.0
	if len(h.cpu) > 0 {
		cpuNow = h.cpu[len(h.cpu)-1]
	}
	cpuMax := max(100, slices.Max(append([]float64{0}, h.cpu...)))
	lines = append(lines, graphLines(fmt.Sprintf("CPU %5.1f%%", cpuNow), h.cpu, cpuMax, graphW, lipgloss.NewStyle().Foreground(colorGreen))...)
	memNow := h.mem[len(h.mem)-1]
	lines = append(lines, "")
	lines = append(lines, graphLines("MEM "+formatBytes(memNow), h.mem, slices.Max(h.mem)*1.25, graphW, lipgloss.NewStyle().Foreground(colorMagenta))...)
	return lines
}

func processDef(ws domain.Workspace, name string) (domain.ProcessDefinition, bool) {
	for _, d := range ws.Processes {
		if d.Name == name {
			return d, true
		}
	}
	return domain.ProcessDefinition{}, false
}

func orNone(s, none string) string {
	if s == "" {
		return faint.Render(none)
	}
	return s
}

func formatBytes(b float64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GiB", b/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.0f MiB", b/(1<<20))
	}
	return fmt.Sprintf("%.0f KiB", b/(1<<10))
}

// graphHeight is how many rows a graph takes.
const graphHeight = 3

// graphLines draws a labelled graph: the label on its first row, the graph
// to its right.
func graphLines(label string, values []float64, top float64, width int, c lipgloss.Style) []string {
	rows := brailleGraph(values, top, width, graphHeight)
	out := make([]string, len(rows))
	for i, r := range rows {
		l := strings.Repeat(" ", 12)
		if i == 0 {
			l = fmt.Sprintf(" %-11s", label)
		}
		out[i] = l + " " + c.Render(r)
	}
	return out
}

// brailleGraph draws the last values as a graph width characters wide and
// height rows high, in braille dots: each character holds two values, each
// with four levels, so the graph has height×4 levels.
func brailleGraph(values []float64, top float64, width, height int) []string {
	n := width * 2
	if len(values) > n {
		values = values[len(values)-n:]
	}
	// Right-align, so the newest value is at the right edge.
	padded := make([]float64, n-len(values), n)
	padded = append(padded, values...)
	levels := make([]int, n)
	for i, v := range padded {
		if top > 0 && v > 0 {
			levels[i] = clamp(int(v/top*float64(height*4)+0.5), 1, height*4)
		}
	}
	// Dots per column, bottom to top, for the left and right halves.
	left := [4]rune{0x40, 0x04, 0x02, 0x01}
	right := [4]rune{0x80, 0x20, 0x10, 0x08}
	rows := make([]string, height)
	for r := range height {
		base := (height - 1 - r) * 4 // levels below this row
		var b strings.Builder
		for c := range width {
			ch := rune(0x2800)
			for k := range 4 {
				if levels[2*c] > base+k {
					ch |= left[k]
				}
				if levels[2*c+1] > base+k {
					ch |= right[k]
				}
			}
			b.WriteRune(ch)
		}
		rows[r] = b.String()
	}
	return rows
}
