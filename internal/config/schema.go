package config

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/helloEmsah/devdock/internal/agent"
	"github.com/helloEmsah/devdock/internal/agent/claude"
	"github.com/helloEmsah/devdock/internal/domain"
)

// Raw types mirror the YAML schema (version 1). They are decoded strictly and
// then converted into domain types by builder; they never leave this package.

type rawConfig struct {
	Version       int              `yaml:"version"`
	Projects      []rawProject     `yaml:"projects"`
	Orchestration rawOrchestration `yaml:"orchestration"`
	UI            rawUI            `yaml:"ui"`
}

type rawUI struct {
	Theme  string `yaml:"theme"`
	Mouse  *bool  `yaml:"mouse"`
	Notify string `yaml:"notify"`
}

type rawOrchestration struct {
	MaxAgents *int `yaml:"max_agents"`
}

type rawProject struct {
	Name       string         `yaml:"name"`
	Path       string         `yaml:"path"`
	Workspaces []rawWorkspace `yaml:"workspaces"`
}

type rawWorkspace struct {
	Name      string       `yaml:"name"`
	Processes []rawProcess `yaml:"processes"`
	Agents    []rawAgent   `yaml:"agents"`
}

type rawAgent struct {
	Name           string   `yaml:"name"`
	Provider       string   `yaml:"provider"`
	Mode           string   `yaml:"mode"`
	WorkingDir     string   `yaml:"working_dir"`
	Model          string   `yaml:"model"`
	PermissionMode string   `yaml:"permission_mode"`
	AllowedTools   []string `yaml:"allowed_tools"`
	MaxBudgetUSD   float64  `yaml:"max_budget_usd"`
	AutoStart      *bool    `yaml:"auto_start"`
}

type rawProcess struct {
	Name       string            `yaml:"name"`
	Mode       string            `yaml:"mode"`
	Executable string            `yaml:"executable"`
	Args       []string          `yaml:"args"`
	WorkingDir string            `yaml:"working_dir"`
	Env        map[string]string `yaml:"env"`
	AutoStart  *bool             `yaml:"auto_start"`
	Color      *bool             `yaml:"color"`
}

// builder validates raw configuration and converts it into domain types,
// collecting every problem instead of stopping at the first.
type builder struct {
	root     *yaml.Node
	homeDir  func() (string, error)
	problems []Problem
}

func (b *builder) addf(at fieldPath, format string, args ...any) {
	b.problems = append(b.problems, Problem{
		Line:    lineAt(b.root, at...),
		Field:   at.String(),
		Message: fmt.Sprintf(format, args...),
	})
}

func (b *builder) projects(raw []rawProject) []domain.Project {
	seen := map[string]fieldPath{}
	projects := make([]domain.Project, 0, len(raw))
	for i, rp := range raw {
		at := fieldPath{"projects", i}
		b.checkName(at, rp.Name, "project", seen)
		root := b.projectRoot(at.with("path"), rp.Path)
		projects = append(projects, domain.Project{
			Name:       rp.Name,
			RootPath:   root,
			Workspaces: b.workspaces(at, root, rp.Workspaces),
		})
	}
	return projects
}

func (b *builder) workspaces(project fieldPath, root string, raw []rawWorkspace) []domain.Workspace {
	seen := map[string]fieldPath{}
	workspaces := make([]domain.Workspace, 0, len(raw))
	for i, rw := range raw {
		at := project.with("workspaces", i)
		b.checkName(at, rw.Name, "workspace", seen)
		if len(rw.Processes) == 0 && len(rw.Agents) == 0 {
			b.addf(at.with("processes"), "workspace must define at least one process or agent")
		}
		// Processes and agents share one namespace: both become runtime
		// process IDs.
		names := map[string]fieldPath{}
		workspaces = append(workspaces, domain.Workspace{
			Name:      rw.Name,
			Processes: b.processes(at, root, rw.Processes, names),
			Agents:    b.agents(at, root, rw.Agents, names),
		})
	}
	return workspaces
}

func (b *builder) processes(workspace fieldPath, root string, raw []rawProcess, seen map[string]fieldPath) []domain.ProcessDefinition {
	defs := make([]domain.ProcessDefinition, 0, len(raw))
	for i, rp := range raw {
		at := workspace.with("processes", i)
		b.checkName(at, rp.Name, "process", seen)

		mode, err := domain.ParseMode(rp.Mode)
		if err != nil {
			b.addf(at.with("mode"), "%v", err)
		}

		if rp.Executable == "" {
			b.addf(at.with("executable"), "executable is required")
		} else {
			b.checkNoNUL(at.with("executable"), rp.Executable)
		}
		for j, arg := range rp.Args {
			b.checkNoNUL(at.with("args", j), arg)
		}

		for _, key := range slices.Sorted(maps.Keys(rp.Env)) {
			if key == "" || strings.ContainsAny(key, "=\x00") {
				b.addf(at.with("env", key), "invalid environment variable name %q", key)
			}
			b.checkNoNUL(at.with("env", key), rp.Env[key])
		}

		autoStart := true
		if rp.AutoStart != nil {
			autoStart = *rp.AutoStart
		}

		defs = append(defs, domain.ProcessDefinition{
			Name:       rp.Name,
			Executable: rp.Executable,
			Args:       rp.Args,
			WorkingDir: b.workingDir(at.with("working_dir"), root, rp.WorkingDir),
			Env:        maps.Clone(rp.Env),
			Mode:       mode,
			AutoStart:  autoStart,
			NoColor:    rp.Color != nil && !*rp.Color,
		})
	}
	return defs
}

func (b *builder) agents(workspace fieldPath, root string, raw []rawAgent, seen map[string]fieldPath) []domain.AgentDefinition {
	if len(raw) == 0 {
		return nil
	}
	defs := make([]domain.AgentDefinition, 0, len(raw))
	for i, ra := range raw {
		at := workspace.with("agents", i)
		b.checkName(at, ra.Name, "process or agent", seen)

		mode := domain.ModeInteractive
		switch ra.Mode {
		case "", string(domain.ModeInteractive):
		case string(domain.ModeHeadless):
			mode = domain.ModeHeadless
			if ra.AutoStart != nil && *ra.AutoStart {
				b.addf(at.with("auto_start"), "headless agents need a task to work on and cannot auto_start")
			}
		default:
			b.addf(at.with("mode"), "unsupported agent mode %q (expected %q or %q)", ra.Mode, domain.ModeInteractive, domain.ModeHeadless)
		}
		if ra.MaxBudgetUSD < 0 {
			b.addf(at.with("max_budget_usd"), "max_budget_usd must not be negative")
		} else if ra.MaxBudgetUSD > 0 && mode != domain.ModeHeadless {
			b.addf(at.with("max_budget_usd"), "max_budget_usd applies to headless agents only")
		}

		def := domain.AgentDefinition{
			Name:           ra.Name,
			Provider:       ra.Provider,
			Mode:           mode,
			WorkingDir:     b.workingDir(at.with("working_dir"), root, ra.WorkingDir),
			Model:          ra.Model,
			PermissionMode: ra.PermissionMode,
			AllowedTools:   ra.AllowedTools,
			MaxBudgetUSD:   ra.MaxBudgetUSD,
			AutoStart:      ra.AutoStart != nil && *ra.AutoStart,
		}
		if def.PermissionMode == "" {
			def.PermissionMode = claude.DefaultPermissionMode
		}
		providers := agent.Providers()
		provider, ok := providers[ra.Provider]
		switch {
		case ra.Provider == "":
			b.addf(at.with("provider"), "provider is required (supported: %s)", providerNames(providers))
		case !ok:
			b.addf(at.with("provider"), "unsupported provider %q (supported: %s)", ra.Provider, providerNames(providers))
		default:
			if err := provider.Validate(def); err != nil {
				b.addf(at, "%v", err)
			}
		}
		b.checkNoNUL(at.with("model"), ra.Model)
		for j, tool := range ra.AllowedTools {
			b.checkNoNUL(at.with("allowed_tools", j), tool)
		}
		defs = append(defs, def)
	}
	return defs
}

func providerNames[V any](m map[string]V) string {
	return strings.Join(slices.Sorted(maps.Keys(m)), ", ")
}

func (b *builder) checkName(at fieldPath, name, kind string, seen map[string]fieldPath) {
	field := at.with("name")
	if err := domain.ValidateName(name); err != nil {
		b.addf(field, "%v", err)
		return
	}
	if first, dup := seen[name]; dup {
		b.addf(field, "duplicate %s name %q (first defined at line %d)", kind, name, lineAt(b.root, first...))
		return
	}
	seen[name] = field
}

func (b *builder) checkNoNUL(at fieldPath, s string) {
	if strings.ContainsRune(s, 0) {
		b.addf(at, "must not contain NUL bytes")
	}
}

// projectRoot normalizes a project path, which must be absolute or start with ~/.
func (b *builder) projectRoot(at fieldPath, p string) string {
	if p == "" {
		b.addf(at, "path is required")
		return ""
	}
	expanded, err := expandHome(p, b.homeDir)
	if err != nil {
		b.addf(at, "%v", err)
		return ""
	}
	if !filepath.IsAbs(expanded) {
		b.addf(at, "path %q must be absolute or start with ~/", p)
		return ""
	}
	return filepath.Clean(expanded)
}

// workingDir resolves a process working directory. Relative paths resolve
// against the project root and may point outside it. An empty value means the
// project root.
func (b *builder) workingDir(at fieldPath, root, dir string) string {
	if dir == "" {
		dir = "."
	}
	expanded, err := expandHome(dir, b.homeDir)
	if err != nil {
		b.addf(at, "%v", err)
		return ""
	}
	if filepath.IsAbs(expanded) {
		return filepath.Clean(expanded)
	}
	if root == "" {
		// The project path is invalid and already reported.
		return ""
	}
	return filepath.Join(root, expanded)
}

// fieldPath addresses a node in the config: mapping keys are strings,
// sequence indexes are ints.
type fieldPath []any

func (p fieldPath) with(elems ...any) fieldPath {
	return append(p[:len(p):len(p)], elems...)
}

func (p fieldPath) String() string {
	var b strings.Builder
	for _, e := range p {
		switch v := e.(type) {
		case int:
			b.WriteString("[" + strconv.Itoa(v) + "]")
		case string:
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(v)
		}
	}
	return b.String()
}

// lineAt returns the line of the node addressed by path, falling back to the
// nearest existing ancestor when part of the path is absent.
func lineAt(n *yaml.Node, path ...any) int {
	line := n.Line
	for _, elem := range path {
		n = child(n, elem)
		if n == nil {
			break
		}
		line = n.Line
	}
	return line
}

func child(n *yaml.Node, elem any) *yaml.Node {
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	switch k := elem.(type) {
	case string:
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == k {
					return n.Content[i+1]
				}
			}
		}
	case int:
		if n.Kind == yaml.SequenceNode && k >= 0 && k < len(n.Content) {
			return n.Content[k]
		}
	}
	return nil
}
