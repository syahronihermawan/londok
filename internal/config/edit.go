package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// File edits the projects, workspaces, and processes in a configuration
// file in place. It changes only the lines of the entry concerned, so
// comments and layout elsewhere stay as they are. Every edit is checked by parsing the result: it must be a
// valid configuration that differs from the original exactly as intended,
// or nothing is written.
type File struct {
	Path    string
	HomeDir func() (string, error)
}

// Projects reads the file's projects.
func (f File) Projects() ([]domain.Project, error) {
	data, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg, err := Parse(f.Path, data, f.HomeDir)
	if err != nil {
		return nil, err
	}
	return cfg.Projects, nil
}

// ErrConcurrentEdit reports that the file changed while it was being edited.
var ErrConcurrentEdit = errors.New("the config file changed while it was being edited; try again")

// newConfig is the content of a configuration file created by AddProject.
const newConfig = "version: 1\n"

// AddProject appends a project, creating the file if it does not exist.
func (f File) AddProject(p app.NewProject) error {
	return f.edit(true, func(data []byte) ([]byte, error) {
		return addProject(data, p)
	}, func(before, after *Config) error {
		n := len(before.Projects)
		if len(after.Projects) != n+1 || !reflect.DeepEqual(after.Projects[:n], before.Projects) {
			return errors.New("other projects changed")
		}
		got := after.Projects[n]
		if got.Name != p.Name || got.RootPath != p.Path {
			return fmt.Errorf("added project reads back as %s at %s", got.Name, got.RootPath)
		}
		return nil
	})
}

// UpdateProject changes a project's name or path.
func (f File) UpdateProject(name string, c app.ProjectChange) error {
	return f.edit(false, func(data []byte) ([]byte, error) {
		return updateProject(data, name, c)
	}, func(before, after *Config) error {
		i := slices.IndexFunc(before.Projects, func(p domain.Project) bool { return p.Name == name })
		if i < 0 || len(after.Projects) != len(before.Projects) {
			return errors.New("projects were added or removed")
		}
		for j := range before.Projects {
			if j != i && !reflect.DeepEqual(after.Projects[j], before.Projects[j]) {
				return errors.New("other projects changed")
			}
		}
		got, want := after.Projects[i], before.Projects[i]
		if c.Name != nil {
			want.Name = *c.Name
		}
		if c.Path == nil && !reflect.DeepEqual(got, want) {
			return errors.New("the project changed beyond its name")
		}
		if got.Name != want.Name || (c.Path != nil && got.RootPath != *c.Path) {
			return fmt.Errorf("project reads back as %s at %s", got.Name, got.RootPath)
		}
		return nil
	})
}

// RemoveProject removes a project.
func (f File) RemoveProject(name string) error {
	return f.edit(false, func(data []byte) ([]byte, error) {
		return removeProject(data, name)
	}, func(before, after *Config) error {
		want := slices.DeleteFunc(slices.Clone(before.Projects), func(p domain.Project) bool { return p.Name == name })
		if len(want) == 0 {
			want = nil
		}
		got := after.Projects
		if len(got) == 0 {
			got = nil
		}
		if !reflect.DeepEqual(got, want) {
			return errors.New("other projects changed")
		}
		return nil
	})
}

// AddWorkspace appends a starter workspace to a project.
func (f File) AddWorkspace(project string, w app.NewWorkspace) error {
	return f.edit(false, onDoc(func(d *doc) error {
		l, err := d.workspaces(project)
		if err != nil {
			return err
		}
		return l.add(func(dash, inner int) ([]string, error) { return renderWorkspace(w, dash, inner) })
	}), sameExcept(project, "", func(before, after domain.Project) error {
		n := len(before.Workspaces)
		if len(after.Workspaces) != n+1 || !reflect.DeepEqual(after.Workspaces[:n], before.Workspaces) || after.Workspaces[n].Name != w.Name {
			return errors.New("the workspaces do not read back as expected")
		}
		return nil
	}))
}

// RemoveWorkspace removes a workspace from a project.
func (f File) RemoveWorkspace(project, workspace string) error {
	return f.edit(false, onDoc(func(d *doc) error {
		l, err := d.workspaces(project)
		if err != nil {
			return err
		}
		i, err := l.find(workspace)
		if err != nil {
			return err
		}
		return l.remove(i)
	}), sameExcept(project, "", func(before, after domain.Project) error {
		want := slices.DeleteFunc(slices.Clone(before.Workspaces), func(w domain.Workspace) bool { return w.Name == workspace })
		if !sameList(after.Workspaces, want) {
			return errors.New("the workspaces do not read back as expected")
		}
		return nil
	}))
}

// SaveProcess adds a process to a workspace, or, if original names one,
// replaces it, keeping the comments above it.
func (f File) SaveProcess(project, workspace, original string, p app.ProcessSpec) error {
	return f.edit(false, onDoc(func(d *doc) error {
		l, err := d.processes(project, workspace)
		if err != nil {
			return err
		}
		render := func(dash, inner int) ([]string, error) { return renderProcess(p, dash, inner) }
		if original == "" {
			return l.add(render)
		}
		i, err := l.find(original)
		if err != nil {
			return err
		}
		return l.replace(i, render)
	}), sameExcept(project, workspace, func(before, after domain.Project) error {
		bw, _ := before.Workspace(workspace)
		aw, _ := after.Workspace(workspace)
		want := slices.Clone(bw.Processes)
		i := slices.IndexFunc(want, func(d domain.ProcessDefinition) bool { return d.Name == original })
		if original == "" || i < 0 {
			want = append(want, domain.ProcessDefinition{})
			i = len(want) - 1
		}
		if len(aw.Processes) != len(want) {
			return errors.New("the processes do not read back as expected")
		}
		got := aw.Processes[i]
		want[i] = domain.ProcessDefinition{Name: p.Name, Executable: p.Executable, WorkingDir: got.WorkingDir,
			Mode: p.Mode, AutoStart: p.AutoStart, NoColor: p.NoColor, Ready: p.Ready, Restart: p.Restart}
		if len(p.DependsOn) > 0 {
			want[i].DependsOn = p.DependsOn
		}
		if len(p.Args) > 0 {
			want[i].Args = p.Args
		}
		if len(p.Env) > 0 {
			want[i].Env = p.Env
		}
		if !sameList(aw.Processes, want) || !sameList(aw.Agents, bw.Agents) || !f.sameDir(after.RootPath, p.WorkingDir, got.WorkingDir) {
			return fmt.Errorf("process %s does not read back as expected", p.Name)
		}
		return nil
	}))
}

// RemoveProcess removes a process from a workspace.
func (f File) RemoveProcess(project, workspace, process string) error {
	return f.edit(false, onDoc(func(d *doc) error {
		l, err := d.processes(project, workspace)
		if err != nil {
			return err
		}
		i, err := l.find(process)
		if err != nil {
			return err
		}
		return l.remove(i)
	}), sameExcept(project, workspace, func(before, after domain.Project) error {
		bw, _ := before.Workspace(workspace)
		aw, _ := after.Workspace(workspace)
		want := slices.DeleteFunc(slices.Clone(bw.Processes), func(d domain.ProcessDefinition) bool { return d.Name == process })
		if !sameList(aw.Processes, want) || !sameList(aw.Agents, bw.Agents) {
			return errors.New("the processes do not read back as expected")
		}
		return nil
	}))
}

// Process reads a process as written, and whether it has comments that
// saving it would drop.
func (f File) Process(project, workspace, process string) (app.ProcessSpec, bool, error) {
	data, err := os.ReadFile(f.Path)
	if err != nil {
		return app.ProcessSpec{}, false, fmt.Errorf("read config: %w", err)
	}
	d, err := parseDoc(data)
	if err != nil {
		return app.ProcessSpec{}, false, err
	}
	l, err := d.processes(project, workspace)
	if err != nil {
		return app.ProcessSpec{}, false, err
	}
	i, err := l.find(process)
	if err != nil {
		return app.ProcessSpec{}, false, err
	}
	var raw rawProcess
	if err := l.items()[i].Decode(&raw); err != nil {
		return app.ProcessSpec{}, false, fmt.Errorf("process %s: %w", process, err)
	}
	mode, err := domain.ParseMode(raw.Mode)
	if err != nil {
		return app.ProcessSpec{}, false, fmt.Errorf("process %s: %w", process, err)
	}
	spec := app.ProcessSpec{Name: raw.Name, Mode: mode, Executable: raw.Executable, Args: raw.Args,
		WorkingDir: raw.WorkingDir, Env: raw.Env, AutoStart: raw.AutoStart == nil || *raw.AutoStart,
		NoColor: raw.Color != nil && !*raw.Color, DependsOn: raw.DependsOn, Restart: domain.RestartPolicy(raw.Restart)}
	if spec.Restart == "never" {
		spec.Restart = domain.RestartNever
	}
	if r := raw.Ready; r != nil {
		spec.Ready = domain.ReadyCheck{Port: r.Port, HTTP: r.HTTP, Log: r.Log}
		if r.Timeout != "" {
			if spec.Ready.Timeout, err = time.ParseDuration(r.Timeout); err != nil {
				return app.ProcessSpec{}, false, fmt.Errorf("process %s: ready timeout: %w", process, err)
			}
		}
	}
	comments, err := l.hasInnerComments(i)
	return spec, comments, err
}

// SaveAgent adds an agent to a workspace, or, if original names one,
// replaces it, keeping the comments above it.
func (f File) SaveAgent(project, workspace, original string, a app.AgentSpec) error {
	return f.edit(false, onDoc(func(d *doc) error {
		l, err := d.agents(project, workspace)
		if err != nil {
			return err
		}
		render := func(dash, inner int) ([]string, error) { return renderAgent(a, dash, inner) }
		if original == "" {
			return l.add(render)
		}
		i, err := l.find(original)
		if err != nil {
			return err
		}
		return l.replace(i, render)
	}), sameExcept(project, workspace, func(before, after domain.Project) error {
		bw, _ := before.Workspace(workspace)
		aw, _ := after.Workspace(workspace)
		want := slices.Clone(bw.Agents)
		i := slices.IndexFunc(want, func(d domain.AgentDefinition) bool { return d.Name == original })
		if original == "" || i < 0 {
			want = append(want, domain.AgentDefinition{})
			i = len(want) - 1
		}
		if len(aw.Agents) != len(want) {
			return errors.New("the agents do not read back as expected")
		}
		got := aw.Agents[i]
		want[i] = a.Definition()
		want[i].WorkingDir = got.WorkingDir
		if len(a.AllowedTools) == 0 {
			want[i].AllowedTools = nil
		}
		if len(a.Env) == 0 {
			want[i].Env = nil
		}
		if want[i].PermissionMode == "" {
			want[i].PermissionMode = defaultPermissionMode(a.Provider)
		}
		if !sameList(aw.Agents, want) || !sameList(aw.Processes, bw.Processes) || !f.sameDir(after.RootPath, a.WorkingDir, got.WorkingDir) {
			return fmt.Errorf("agent %s does not read back as expected", a.Name)
		}
		return nil
	}))
}

// RemoveAgent removes an agent from a workspace.
func (f File) RemoveAgent(project, workspace, agent string) error {
	return f.edit(false, onDoc(func(d *doc) error {
		l, err := d.agents(project, workspace)
		if err != nil {
			return err
		}
		i, err := l.find(agent)
		if err != nil {
			return err
		}
		return l.remove(i)
	}), sameExcept(project, workspace, func(before, after domain.Project) error {
		bw, _ := before.Workspace(workspace)
		aw, _ := after.Workspace(workspace)
		want := slices.DeleteFunc(slices.Clone(bw.Agents), func(d domain.AgentDefinition) bool { return d.Name == agent })
		if !sameList(aw.Agents, want) || !sameList(aw.Processes, bw.Processes) {
			return errors.New("the agents do not read back as expected")
		}
		return nil
	}))
}

// Agent reads an agent as written, and whether saving it would drop
// comments inside it.
func (f File) Agent(project, workspace, agent string) (app.AgentSpec, bool, error) {
	data, err := os.ReadFile(f.Path)
	if err != nil {
		return app.AgentSpec{}, false, fmt.Errorf("read config: %w", err)
	}
	d, err := parseDoc(data)
	if err != nil {
		return app.AgentSpec{}, false, err
	}
	l, err := d.agents(project, workspace)
	if err != nil {
		return app.AgentSpec{}, false, err
	}
	i, err := l.find(agent)
	if err != nil {
		return app.AgentSpec{}, false, err
	}
	var raw rawAgent
	if err := l.items()[i].Decode(&raw); err != nil {
		return app.AgentSpec{}, false, fmt.Errorf("agent %s: %w", agent, err)
	}
	mode := domain.ModeInteractive
	if raw.Mode == string(domain.ModeHeadless) {
		mode = domain.ModeHeadless
	}
	perm := raw.PermissionMode
	if perm == "" {
		perm = defaultPermissionMode(raw.Provider)
	}
	spec := app.AgentSpec{Name: raw.Name, Provider: raw.Provider, Mode: mode, WorkingDir: raw.WorkingDir, Env: raw.Env, Model: raw.Model,
		PermissionMode: perm, AllowedTools: raw.AllowedTools, ProviderAgent: raw.ProviderAgent, MaxBudgetUSD: raw.MaxBudgetUSD,
		AutoStart: raw.AutoStart != nil && *raw.AutoStart}
	comments, err := l.hasInnerComments(i)
	return spec, comments, err
}

// sameDir reports whether dir, as written, resolves to resolved.
func (f File) sameDir(root, dir, resolved string) bool {
	if dir == "" {
		dir = "."
	}
	expanded, err := expandHome(dir, f.HomeDir)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(expanded) {
		expanded = filepath.Join(root, expanded)
	}
	return filepath.Clean(expanded) == resolved
}

// onDoc adapts a change to the parsed document into a change to the bytes.
func onDoc(change func(*doc) error) func([]byte) ([]byte, error) {
	return func(data []byte) ([]byte, error) {
		d, err := parseDoc(data)
		if err != nil {
			return nil, err
		}
		if err := change(d); err != nil {
			return nil, err
		}
		return d.bytes(), nil
	}
}

// sameExcept checks that only one project changed, and that within it only
// the given workspace changed (all of it if workspace is empty), and then
// checks that project with check.
func sameExcept(project, workspace string, check func(before, after domain.Project) error) func(before, after *Config) error {
	return func(before, after *Config) error {
		if len(before.Projects) != len(after.Projects) {
			return errors.New("projects were added or removed")
		}
		for i, b := range before.Projects {
			a := after.Projects[i]
			if b.Name != project {
				if !reflect.DeepEqual(a, b) {
					return fmt.Errorf("project %s changed", b.Name)
				}
				continue
			}
			if a.Name != b.Name || a.RootPath != b.RootPath {
				return fmt.Errorf("project %s changed", b.Name)
			}
			if workspace != "" {
				if len(a.Workspaces) != len(b.Workspaces) {
					return errors.New("workspaces were added or removed")
				}
				for j, bw := range b.Workspaces {
					if bw.Name != workspace && !reflect.DeepEqual(a.Workspaces[j], bw) {
						return fmt.Errorf("workspace %s changed", bw.Name)
					}
				}
			}
			if err := check(b, a); err != nil {
				return err
			}
		}
		return nil
	}
}

// sameList compares lists, treating nil and empty alike.
func sameList[T any](a, b []T) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

// edit reads the file, applies change, checks the result, and replaces the
// file atomically.
func (f File) edit(create bool, change func([]byte) ([]byte, error), check func(before, after *Config) error) error {
	path, err := filepath.EvalSymlinks(f.Path)
	if errors.Is(err, fs.ErrNotExist) && create {
		path, err = f.Path, nil
	}
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	data, err := os.ReadFile(path)
	original := data // what the file must still hold when it is replaced
	perm := fs.FileMode(0o600)
	switch {
	case errors.Is(err, fs.ErrNotExist) && create:
		data, original = []byte(newConfig), nil
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("create config directory: %w", err)
		}
	case err != nil:
		return fmt.Errorf("read config: %w", err)
	default:
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("config: %w", err)
		}
		perm = info.Mode().Perm()
	}

	before, err := Parse(path, data, f.HomeDir)
	if err != nil {
		return fmt.Errorf("fix the config before changing it here: %w", err)
	}
	edited, err := change(data)
	if err != nil {
		return err
	}
	after, err := Parse(path, edited, f.HomeDir)
	if err != nil {
		return fmt.Errorf("the change would make the config invalid, so it was not saved: %w", err)
	}
	if err := check(before, after); err != nil {
		return fmt.Errorf("the edited config did not read back as intended (%v), so it was not saved; edit %s by hand", err, path)
	}
	if !reflect.DeepEqual(after.Orchestration, before.Orchestration) || !reflect.DeepEqual(after.UI, before.UI) {
		return fmt.Errorf("the edited config changed other settings, so it was not saved; edit %s by hand", path)
	}
	return replaceFile(path, original, edited, perm)
}

// replaceFile writes data to path through a temporary file and rename,
// unless the file no longer holds original.
func replaceFile(path string, original, data []byte, perm fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	defer os.Remove(tmp.Name()) // fails harmlessly after the rename
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(perm)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	current, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read config: %w", err)
	}
	if !bytes.Equal(current, original) {
		return ErrConcurrentEdit
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	return nil
}

// doc is a configuration file's lines and parsed nodes.
type doc struct {
	lines []string // each with its line ending
	root  *yaml.Node
}

func parseDoc(data []byte) (*doc, error) {
	root, problems := parseDocument(data)
	if len(problems) > 0 {
		return nil, &ValidationError{Source: "config", Problems: problems}
	}
	d := &doc{root: root, lines: strings.SplitAfter(string(data), "\n")}
	if d.lines[len(d.lines)-1] == "" {
		d.lines = d.lines[:len(d.lines)-1]
	}
	if n := len(d.lines); n > 0 && !strings.HasSuffix(d.lines[n-1], "\n") {
		d.lines[n-1] += "\n"
	}
	return d, nil
}

func (d *doc) bytes() []byte { return []byte(strings.Join(d.lines, "")) }

// list is a block sequence of named mappings (projects, workspaces, or
// processes) stored under a key in a mapping.
type list struct {
	d     *doc
	what  string // "project", "workspace", "process"
	name  string // the key: "projects", ...
	key   *yaml.Node
	value *yaml.Node // nil when the key is missing
	// ownerEnd is the line index where a missing key is inserted, and
	// keyCol the column of the owner's keys.
	ownerEnd, keyCol int
	top              bool
}

// projects returns the file's projects list.
func (d *doc) projects() (*list, error) {
	return d.list(d.root, "projects", "project", len(d.lines), 0, true)
}

func (d *doc) list(owner *yaml.Node, name, what string, ownerEnd, keyCol int, top bool) (*list, error) {
	l := &list{d: d, what: what, name: name, ownerEnd: ownerEnd, keyCol: keyCol, top: top}
	for i := 0; i+1 < len(owner.Content); i += 2 {
		if owner.Content[i].Value == name {
			l.key, l.value = owner.Content[i], owner.Content[i+1]
		}
	}
	if l.value != nil && l.value.Kind == yaml.SequenceNode && len(l.value.Content) > 0 {
		if l.value.Style&yaml.FlowStyle != 0 {
			return nil, fmt.Errorf("line %d: %s are written in flow style ([...]); edit the config by hand", l.key.Line, name)
		}
		for _, item := range l.value.Content {
			if item.Kind != yaml.MappingNode || item.Style&yaml.FlowStyle != 0 {
				return nil, fmt.Errorf("line %d: %s are expected as block mappings (- name: ...); edit the config by hand", item.Line, name)
			}
		}
	}
	return l, nil
}

func (l *list) items() []*yaml.Node {
	if l.value == nil || l.value.Kind != yaml.SequenceNode {
		return nil
	}
	return l.value.Content
}

// find returns the index of the named item.
func (l *list) find(name string) (int, error) {
	for i, item := range l.items() {
		if v := child(item, "name"); v != nil && v.Value == name {
			return i, nil
		}
	}
	return 0, fmt.Errorf("%s %q: %w", l.what, name, app.ErrNotFound)
}

// sub returns the list under key in item i, such as a project's workspaces.
func (l *list) sub(i int, name, what string) (*list, error) {
	_, _, end, _, err := l.extent(i)
	if err != nil {
		return nil, err
	}
	item := l.items()[i]
	return l.d.list(item, name, what, end, item.Column-1, false)
}

// extent returns the lines [start, end) of item i, including comments
// directly above it and comments indented inside it; first is the line of
// its dash, at column dash.
func (l *list) extent(i int) (start, first, end, dash int, err error) {
	lines := l.d.lines
	item := l.items()[i]
	first = item.Line - 1
	line := lines[first]
	dash = strings.IndexByte(line, '-')
	if dash < 0 || strings.TrimSpace(line[:dash]) != "" || dash >= item.Column-1 {
		return 0, 0, 0, 0, fmt.Errorf("line %d: expected the %s to start with \"- \"; edit the config by hand", item.Line, l.what)
	}
	start = first
	for start > l.key.Line && isComment(lines[start-1]) && indent(lines[start-1]) >= dash {
		start--
	}
	end = first + 1
	for end < len(lines) {
		ln := lines[end]
		if !isBlank(ln) && !isComment(ln) && indent(ln) <= dash {
			break // the next item, or what follows the list
		}
		end++
	}
	for end > first+1 && (isBlank(lines[end-1]) || (isComment(lines[end-1]) && indent(lines[end-1]) <= dash)) {
		end--
	}
	return start, first, end, dash, nil
}

// spaced reports whether the list's items are separated by blank lines.
func (l *list) spaced() bool {
	items := l.items()
	if len(items) < 2 {
		return l.top
	}
	_, _, end, _, err := l.extent(0)
	return err == nil && end < len(l.d.lines) && isBlank(l.d.lines[end])
}

// add appends an item rendered with its dash at column dash and its keys at
// column inner.
func (l *list) add(render func(dash, inner int) ([]string, error)) error {
	d := l.d
	var at, dash, inner int
	var head []string
	switch items := l.items(); {
	case l.value == nil:
		at, dash, inner = l.ownerEnd, l.keyCol+2, l.keyCol+4
		head = []string{strings.Repeat(" ", l.keyCol) + l.name + ":\n"}
		if l.top {
			head = append([]string{"\n"}, head...)
		}
	case len(items) > 0:
		last := len(items) - 1
		_, _, end, col, err := l.extent(last)
		if err != nil {
			return err
		}
		at, dash, inner = end, col, items[last].Column-1
		if l.spaced() {
			head = []string{"\n"}
		}
	default:
		// An empty list: "key:", "key: []", or "key: ~".
		empty := regexp.MustCompile(`^(\s*` + regexp.QuoteMeta(l.name) + `:)\s*(\[\s*\]|~|null)?\s*?(\s+#.*)?$`)
		m := empty.FindStringSubmatch(strings.TrimRight(d.lines[l.key.Line-1], "\r\n"))
		if m == nil {
			return fmt.Errorf("line %d: unexpected %s value; edit the config by hand", l.key.Line, l.name)
		}
		d.lines[l.key.Line-1] = m[1] + m[3] + "\n"
		at, dash, inner = l.key.Line, l.key.Column-1+2, l.key.Column-1+4
	}
	block, err := render(dash, inner)
	if err != nil {
		return err
	}
	d.lines = slices.Concat(d.lines[:at], head, block, d.lines[at:])
	return nil
}

// remove deletes item i.
func (l *list) remove(i int) error {
	start, _, end, _, err := l.extent(i)
	if err != nil {
		return err
	}
	lines := l.d.lines
	// Drop the blank line that separated the item from the next one, or
	// from the previous one when nothing follows.
	switch before := start - 1; {
	case end < len(lines) && isBlank(lines[end]) && (before < 0 || before == l.key.Line-1 || isBlank(lines[before])):
		end++
	case before >= 0 && before != l.key.Line-1 && isBlank(lines[before]) && (end == len(lines) || !isBlank(lines[end])):
		start--
	}
	l.d.lines = slices.Concat(lines[:start], lines[end:])
	return nil
}

// replace rewrites item i, keeping the comments above it.
func (l *list) replace(i int, render func(dash, inner int) ([]string, error)) error {
	_, first, end, dash, err := l.extent(i)
	if err != nil {
		return err
	}
	block, err := render(dash, l.items()[i].Column-1)
	if err != nil {
		return err
	}
	l.d.lines = slices.Concat(l.d.lines[:first], block, l.d.lines[end:])
	return nil
}

// hasInnerComments reports whether item i has comments that replace would
// drop: comment lines inside it, or comments after its values.
func (l *list) hasInnerComments(i int) (bool, error) {
	_, first, end, _, err := l.extent(i)
	if err != nil {
		return false, err
	}
	for _, line := range l.d.lines[first+1 : end] {
		if isComment(line) {
			return true, nil
		}
	}
	var walk func(n *yaml.Node) bool
	walk = func(n *yaml.Node) bool {
		if n.LineComment != "" || n.FootComment != "" {
			return true
		}
		for _, c := range n.Content {
			if walk(c) {
				return true
			}
		}
		return false
	}
	return walk(l.items()[i]), nil
}

// workspaces returns a project's workspaces list.
func (d *doc) workspaces(project string) (*list, error) {
	projects, err := d.projects()
	if err != nil {
		return nil, err
	}
	i, err := projects.find(project)
	if err != nil {
		return nil, err
	}
	return projects.sub(i, "workspaces", "workspace")
}

// processes returns a workspace's processes list.
func (d *doc) processes(project, workspace string) (*list, error) {
	return d.workspaceList(project, workspace, "processes", "process")
}

// agents returns a workspace's agents list.
func (d *doc) agents(project, workspace string) (*list, error) {
	return d.workspaceList(project, workspace, "agents", "agent")
}

func (d *doc) workspaceList(project, workspace, key, what string) (*list, error) {
	workspaces, err := d.workspaces(project)
	if err != nil {
		return nil, err
	}
	i, err := workspaces.find(workspace)
	if err != nil {
		return nil, fmt.Errorf("workspace %q in project %q: %w", workspace, project, app.ErrNotFound)
	}
	return workspaces.sub(i, key, what)
}

func addProject(data []byte, p app.NewProject) ([]byte, error) {
	d, err := parseDoc(data)
	if err != nil {
		return nil, err
	}
	projects, err := d.projects()
	if err != nil {
		return nil, err
	}
	if err := projects.add(func(dash, inner int) ([]string, error) { return renderProject(p, dash, inner) }); err != nil {
		return nil, err
	}
	return d.bytes(), nil
}

// renderProject writes a project entry with its dash at column dash and its
// keys at column inner.
func renderProject(p app.NewProject, dash, inner int) ([]string, error) {
	if err := singleLine(p.Name, p.Path); err != nil {
		return nil, err
	}
	key := strings.Repeat(" ", inner)
	lines := []string{
		item(dash, inner) + "name: " + scalar(p.Name) + "\n",
		key + "path: " + scalar(p.Path) + "\n",
	}
	if p.Workspace != "" {
		ws, err := renderWorkspace(app.NewWorkspace{Name: p.Workspace, Shell: p.Shell}, inner+2, inner+4)
		if err != nil {
			return nil, err
		}
		lines = append(lines, key+"workspaces:\n")
		lines = append(lines, ws...)
	}
	return lines, nil
}

// renderWorkspace writes a starter workspace: a shell, the tools asked for,
// and a Claude Code agent unless NoAgent is set.
func renderWorkspace(w app.NewWorkspace, dash, inner int) ([]string, error) {
	if err := singleLine(append([]string{w.Name, w.Shell}, w.Tools...)...); err != nil {
		return nil, err
	}
	key := strings.Repeat(" ", inner)
	in := func(n int) string { return key + strings.Repeat("  ", n) }
	lines := []string{
		item(dash, inner) + "name: " + scalar(w.Name),
		key + "processes:",
		in(1) + "- name: shell",
		in(2) + "mode: interactive",
		in(2) + "executable: " + scalar(w.Shell),
		in(2) + "auto_start: false",
	}
	for _, t := range w.Tools {
		lines = append(lines,
			in(1)+"- name: "+scalar(t),
			in(2)+"mode: interactive",
			in(2)+"executable: "+scalar(t),
			in(2)+"auto_start: false",
		)
	}
	if !w.NoAgent {
		lines = append(lines,
			key+"agents:",
			in(1)+"# Claude Code; you answer its permission prompts.",
			in(1)+"- name: claude",
			in(2)+"provider: claude",
			in(2)+"permission_mode: manual",
		)
	}
	for i := range lines {
		lines[i] += "\n"
	}
	return lines, nil
}

// renderProcess writes a process entry.
func renderProcess(p app.ProcessSpec, dash, inner int) ([]string, error) {
	values := append([]string{p.Name, p.Executable, p.WorkingDir, string(p.Mode), p.Ready.HTTP, p.Ready.Log}, p.Args...)
	values = append(values, p.DependsOn...)
	if err := singleLine(append(values, envValues(p.Env)...)...); err != nil {
		return nil, err
	}
	key := strings.Repeat(" ", inner)
	lines := []string{
		item(dash, inner) + "name: " + scalar(p.Name),
		key + "mode: " + scalar(string(p.Mode)),
		key + "executable: " + scalar(p.Executable),
	}
	if len(p.Args) > 0 {
		quoted := make([]string, len(p.Args))
		for i, a := range p.Args {
			quoted[i] = strconv.Quote(a)
		}
		lines = append(lines, key+"args: ["+strings.Join(quoted, ", ")+"]")
	}
	if p.WorkingDir != "" {
		lines = append(lines, key+"working_dir: "+scalar(p.WorkingDir))
	}
	lines = append(lines, renderEnv(key, p.Env)...)
	lines = append(lines, key+"auto_start: "+strconv.FormatBool(p.AutoStart))
	if p.NoColor {
		lines = append(lines, key+"color: false")
	}
	if len(p.DependsOn) > 0 {
		quoted := make([]string, len(p.DependsOn))
		for i, d := range p.DependsOn {
			quoted[i] = strconv.Quote(d)
		}
		lines = append(lines, key+"depends_on: ["+strings.Join(quoted, ", ")+"]")
	}
	if !p.Ready.IsZero() {
		lines = append(lines, key+"ready:")
		switch {
		case p.Ready.Port != 0:
			lines = append(lines, key+"  port: "+strconv.Itoa(p.Ready.Port))
		case p.Ready.HTTP != "":
			lines = append(lines, key+"  http: "+scalar(p.Ready.HTTP))
		default:
			lines = append(lines, key+"  log: "+scalar(p.Ready.Log))
		}
		if p.Ready.Timeout > 0 {
			lines = append(lines, key+"  timeout: "+p.Ready.Timeout.String())
		}
	}
	if p.Restart != domain.RestartNever {
		lines = append(lines, key+"restart: "+string(p.Restart))
	}
	for i := range lines {
		lines[i] += "\n"
	}
	return lines, nil
}

// renderAgent writes an agent entry. The permission mode is always written,
// so the file says what the agent may do.
func renderAgent(a app.AgentSpec, dash, inner int) ([]string, error) {
	values := append([]string{a.Name, a.Provider, a.WorkingDir, a.Model, a.PermissionMode, a.ProviderAgent, string(a.Mode)}, a.AllowedTools...)
	if err := singleLine(append(values, envValues(a.Env)...)...); err != nil {
		return nil, err
	}
	key := strings.Repeat(" ", inner)
	lines := []string{
		item(dash, inner) + "name: " + scalar(a.Name),
		key + "provider: " + scalar(a.Provider),
	}
	if a.Mode == domain.ModeHeadless {
		lines = append(lines, key+"mode: headless")
	}
	if a.ProviderAgent != "" {
		lines = append(lines, key+"provider_agent: "+scalar(a.ProviderAgent))
	}
	perm := a.PermissionMode
	if perm == "" {
		perm = defaultPermissionMode(a.Provider)
	}
	lines = append(lines, key+"permission_mode: "+scalar(perm))
	if a.Model != "" {
		lines = append(lines, key+"model: "+scalar(a.Model))
	}
	if len(a.AllowedTools) > 0 {
		quoted := make([]string, len(a.AllowedTools))
		for i, t := range a.AllowedTools {
			quoted[i] = strconv.Quote(t)
		}
		lines = append(lines, key+"allowed_tools: ["+strings.Join(quoted, ", ")+"]")
	}
	if a.MaxBudgetUSD > 0 {
		lines = append(lines, key+"max_budget_usd: "+strconv.FormatFloat(a.MaxBudgetUSD, 'f', -1, 64))
	}
	if a.WorkingDir != "" {
		lines = append(lines, key+"working_dir: "+scalar(a.WorkingDir))
	}
	lines = append(lines, renderEnv(key, a.Env)...)
	if a.AutoStart {
		lines = append(lines, key+"auto_start: true")
	}
	for i := range lines {
		lines[i] += "\n"
	}
	return lines, nil
}

// renderEnv writes an env map, sorted by name, at indent key.
func renderEnv(key string, env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	lines := []string{key + "env:"}
	for _, k := range slices.Sorted(maps.Keys(env)) {
		lines = append(lines, key+"  "+scalar(k)+": "+scalar(env[k]))
	}
	return lines
}

// envValues lists an env map's names and values, for singleLine.
func envValues(env map[string]string) []string {
	var values []string
	for k, v := range env {
		values = append(values, k, v)
	}
	return values
}

// item starts a list item: its dash, then the first key at column inner.
func item(dash, inner int) string {
	return strings.Repeat(" ", dash) + "-" + strings.Repeat(" ", max(inner-dash-1, 1))
}

func singleLine(values ...string) error {
	for _, s := range values {
		if strings.ContainsAny(s, "\r\n") {
			return fmt.Errorf("%q: line breaks are not allowed", s)
		}
	}
	return nil
}

func removeProject(data []byte, name string) ([]byte, error) {
	d, err := parseDoc(data)
	if err != nil {
		return nil, err
	}
	projects, err := d.projects()
	if err != nil {
		return nil, err
	}
	i, err := projects.find(name)
	if err != nil {
		return nil, err
	}
	if err := projects.remove(i); err != nil {
		return nil, err
	}
	return d.bytes(), nil
}

func updateProject(data []byte, name string, c app.ProjectChange) ([]byte, error) {
	d, err := parseDoc(data)
	if err != nil {
		return nil, err
	}
	projects, err := d.projects()
	if err != nil {
		return nil, err
	}
	i, err := projects.find(name)
	if err != nil {
		return nil, err
	}
	item := projects.items()[i]
	set := func(field, value string) error {
		if err := singleLine(value); err != nil {
			return err
		}
		var k, v *yaml.Node
		for j := 0; j+1 < len(item.Content); j += 2 {
			if item.Content[j].Value == field {
				k, v = item.Content[j], item.Content[j+1]
			}
		}
		if v == nil || v.Kind != yaml.ScalarNode || v.Line != k.Line || v.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			return fmt.Errorf("line %d: %s is not a single-line value; edit the config by hand", item.Line, field)
		}
		line := d.lines[v.Line-1]
		prefix := line[:min(v.Column-1, len(line))]
		if strings.IndexFunc(prefix, func(r rune) bool { return r > 0x7f }) >= 0 {
			return fmt.Errorf("line %d: unexpected characters before %s; edit the config by hand", v.Line, field)
		}
		comment := v.LineComment
		if comment == "" {
			comment = k.LineComment
		}
		if comment != "" {
			comment = " " + comment
		}
		d.lines[v.Line-1] = prefix + scalar(value) + comment + "\n"
		return nil
	}
	if c.Name != nil {
		if err := set("name", *c.Name); err != nil {
			return nil, err
		}
	}
	if c.Path != nil {
		if err := set("path", *c.Path); err != nil {
			return nil, err
		}
	}
	return d.bytes(), nil
}

// scalar renders a string as a YAML scalar, quoted when needed.
func scalar(s string) string {
	b, err := yaml.Marshal(s)
	if err != nil {
		return fmt.Sprintf("%q", s)
	}
	return strings.TrimSuffix(string(b), "\n")
}

func isBlank(line string) bool { return strings.TrimSpace(line) == "" }

func isComment(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), "#") }

func indent(line string) int { return len(line) - len(strings.TrimLeft(line, " \t")) }
