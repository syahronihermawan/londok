package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/helloEmsah/devdock/internal/app"
	"github.com/helloEmsah/devdock/internal/domain"
)

// File edits the projects in a configuration file in place. It changes only
// the lines of the project concerned, so comments and layout elsewhere stay
// as they are. Every edit is checked by parsing the result: it must be a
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
		return fmt.Errorf("fix the config before changing projects: %w", err)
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
	if !reflect.DeepEqual(after.Orchestration, before.Orchestration) {
		return fmt.Errorf("the edited config changed orchestration settings, so it was not saved; edit %s by hand", path)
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

// projectsDoc locates the projects list in a configuration file's lines.
type projectsDoc struct {
	lines []string // each with its line ending
	key   *yaml.Node
	value *yaml.Node // nil when there is no projects key
}

func locateProjects(data []byte) (*projectsDoc, error) {
	root, problems := parseDocument(data)
	if len(problems) > 0 {
		return nil, &ValidationError{Source: "config", Problems: problems}
	}
	d := &projectsDoc{lines: strings.SplitAfter(string(data), "\n")}
	if d.lines[len(d.lines)-1] == "" {
		d.lines = d.lines[:len(d.lines)-1]
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "projects" {
			d.key, d.value = root.Content[i], root.Content[i+1]
		}
	}
	if d.value != nil && d.value.Kind == yaml.SequenceNode && len(d.value.Content) > 0 {
		if d.value.Style&yaml.FlowStyle != 0 {
			return nil, errors.New("projects are written in flow style ([...]); edit the config by hand")
		}
		for _, item := range d.value.Content {
			if item.Kind != yaml.MappingNode || item.Style&yaml.FlowStyle != 0 {
				return nil, fmt.Errorf("line %d: projects are expected as block mappings (- name: ...); edit the config by hand", item.Line)
			}
		}
	}
	return d, nil
}

// item returns the index of the named project.
func (d *projectsDoc) item(name string) (int, error) {
	if d.value != nil && d.value.Kind == yaml.SequenceNode {
		for i, item := range d.value.Content {
			if v := child(item, "name"); v != nil && v.Value == name {
				return i, nil
			}
		}
	}
	return 0, fmt.Errorf("project %q: %w", name, app.ErrNotFound)
}

// extent returns the lines [start, end) of project i, including comments
// directly above it and comments indented inside it, and the column of its
// dash.
func (d *projectsDoc) extent(i int) (start, end, dash int, err error) {
	item := d.value.Content[i]
	first := item.Line - 1
	line := d.lines[first]
	dash = strings.IndexByte(line, '-')
	if dash < 0 || strings.TrimSpace(line[:dash]) != "" || dash >= item.Column-1 {
		return 0, 0, 0, fmt.Errorf("line %d: expected the project to start with \"- \"; edit the config by hand", item.Line)
	}
	start = first
	for start > d.key.Line && isComment(d.lines[start-1]) && indent(d.lines[start-1]) >= dash {
		start--
	}
	end = first + 1
	for end < len(d.lines) {
		l := d.lines[end]
		if !isBlank(l) && !isComment(l) && indent(l) <= dash {
			break // the next project, or what follows the list
		}
		end++
	}
	for end > first+1 && (isBlank(d.lines[end-1]) || (isComment(d.lines[end-1]) && indent(d.lines[end-1]) <= dash)) {
		end--
	}
	return start, end, dash, nil
}

func addProject(data []byte, p app.NewProject) ([]byte, error) {
	d, err := locateProjects(data)
	if err != nil {
		return nil, err
	}
	lines := d.lines
	if n := len(lines); n > 0 && !strings.HasSuffix(lines[n-1], "\n") {
		lines[n-1] += "\n"
	}
	var at, dash, inner int
	var head []string
	switch {
	case d.value == nil:
		at, dash, inner = len(lines), 2, 4
		head = []string{"\n", "projects:\n"}
	case d.value.Kind == yaml.SequenceNode && len(d.value.Content) > 0:
		last := len(d.value.Content) - 1
		_, end, col, err := d.extent(last)
		if err != nil {
			return nil, err
		}
		at, dash, inner = end, col, d.value.Content[last].Column-1
		head = []string{"\n"}
	default:
		// An empty list: "projects:", "projects: []", or "projects: ~".
		m := emptyProjects.FindStringSubmatch(strings.TrimRight(lines[d.key.Line-1], "\r\n"))
		if m == nil {
			return nil, fmt.Errorf("line %d: unexpected projects value; edit the config by hand", d.key.Line)
		}
		lines[d.key.Line-1] = m[1] + m[3] + "\n"
		at, dash, inner = d.key.Line, d.key.Column-1+2, d.key.Column-1+4
	}
	block, err := renderProject(p, dash, inner)
	if err != nil {
		return nil, err
	}
	out := slices.Concat(lines[:at], head, block, lines[at:])
	return []byte(strings.Join(out, "")), nil
}

var emptyProjects = regexp.MustCompile(`^(\s*projects:)\s*(\[\s*\]|~|null)?\s*?(\s+#.*)?$`)

// renderProject writes a project entry with its dash at column dash and its
// keys at column inner.
func renderProject(p app.NewProject, dash, inner int) ([]string, error) {
	for _, s := range []string{p.Name, p.Path, p.Workspace, p.Shell} {
		if strings.ContainsAny(s, "\r\n") {
			return nil, fmt.Errorf("%q: line breaks are not allowed", s)
		}
	}
	key := strings.Repeat(" ", inner)
	lines := []string{
		strings.Repeat(" ", dash) + "-" + strings.Repeat(" ", inner-dash-1) + "name: " + scalar(p.Name),
		key + "path: " + scalar(p.Path),
	}
	if p.Workspace != "" {
		in := func(n int) string { return key + strings.Repeat("  ", n) }
		lines = append(lines,
			key+"workspaces:",
			in(1)+"- name: "+scalar(p.Workspace),
			in(2)+"processes:",
			in(3)+"- name: shell",
			in(4)+"mode: interactive",
			in(4)+"executable: "+scalar(p.Shell),
			in(4)+"auto_start: false",
			in(2)+"agents:",
			in(3)+"# Claude Code; you answer its permission prompts.",
			in(3)+"- name: claude",
			in(4)+"provider: claude",
			in(4)+"permission_mode: manual",
		)
	}
	for i := range lines {
		lines[i] += "\n"
	}
	return lines, nil
}

func removeProject(data []byte, name string) ([]byte, error) {
	d, err := locateProjects(data)
	if err != nil {
		return nil, err
	}
	i, err := d.item(name)
	if err != nil {
		return nil, err
	}
	start, end, _, err := d.extent(i)
	if err != nil {
		return nil, err
	}
	lines := d.lines
	// Drop the blank line that separated the project from the next one,
	// unless it also separates what comes before from what follows.
	switch before := start - 1; {
	case end < len(lines) && isBlank(lines[end]) && (before < 0 || before == d.key.Line-1 || isBlank(lines[before])):
		end++
	case end == len(lines) && before >= 0 && isBlank(lines[before]):
		start--
	}
	out := slices.Concat(lines[:start], lines[end:])
	return []byte(strings.Join(out, "")), nil
}

func updateProject(data []byte, name string, c app.ProjectChange) ([]byte, error) {
	d, err := locateProjects(data)
	if err != nil {
		return nil, err
	}
	i, err := d.item(name)
	if err != nil {
		return nil, err
	}
	item := d.value.Content[i]
	set := func(field, value string) error {
		if strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("%q: line breaks are not allowed", value)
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
	return []byte(strings.Join(d.lines, "")), nil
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
