package config

import (
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/syahronihermawan/londok/internal/agent"
	"github.com/syahronihermawan/londok/internal/domain"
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
	Name           string            `yaml:"name"`
	Provider       string            `yaml:"provider"`
	Mode           string            `yaml:"mode"`
	WorkingDir     string            `yaml:"working_dir"`
	Env            map[string]string `yaml:"env"`
	Model          string            `yaml:"model"`
	PermissionMode string            `yaml:"permission_mode"`
	AllowedTools   []string          `yaml:"allowed_tools"`
	ProviderAgent  string            `yaml:"provider_agent"`
	MaxBudgetUSD   float64           `yaml:"max_budget_usd"`
	AutoStart      *bool             `yaml:"auto_start"`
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
	DependsOn  []string          `yaml:"depends_on"`
	Ready      *rawReady         `yaml:"ready"`
	Restart    string            `yaml:"restart"`
}

type rawReady struct {
	Port    int    `yaml:"port"`
	HTTP    string `yaml:"http"`
	Log     string `yaml:"log"`
	Timeout string `yaml:"timeout"`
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
		procs := b.processes(at, root, rw.Processes, names)
		b.checkDependencies(at, procs)
		workspaces = append(workspaces, domain.Workspace{
			Name:      rw.Name,
			Processes: procs,
			Agents:    b.agents(at, root, rw.Agents, names),
		})
	}
	return workspaces
}

func (b *builder) restartPolicy(at fieldPath, s string, mode domain.Mode) domain.RestartPolicy {
	p := domain.RestartPolicy(s)
	switch p {
	case domain.RestartNever, "never":
		return domain.RestartNever
	case domain.RestartOnFailure, domain.RestartAlways:
		if mode == domain.ModeInteractive {
			b.addf(at, "restart applies to managed processes only")
		}
	default:
		b.addf(at, "unsupported restart %q (expected never, on-failure, or always)", s)
	}
	return p
}

// maxReadyTimeout bounds a ready check's timeout.
const maxReadyTimeout = 10 * time.Minute

// readyCheck validates a ready check: exactly one of port, http, and log.
func (b *builder) readyCheck(at fieldPath, raw *rawReady) domain.ReadyCheck {
	if raw == nil {
		return domain.ReadyCheck{}
	}
	c := domain.ReadyCheck{Port: raw.Port, HTTP: raw.HTTP, Log: raw.Log}
	set := 0
	for _, ok := range []bool{raw.Port != 0, raw.HTTP != "", raw.Log != ""} {
		if ok {
			set++
		}
	}
	if set != 1 {
		b.addf(at, "ready needs exactly one of port, http, and log")
	}
	if raw.Port != 0 && (raw.Port < 1 || raw.Port > 65535) {
		b.addf(at.with("port"), "port must be between 1 and 65535")
	}
	if raw.HTTP != "" {
		if u, err := url.Parse(raw.HTTP); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			b.addf(at.with("http"), "http must be an http:// or https:// URL")
		}
	}
	b.checkNoNUL(at.with("log"), raw.Log)
	if raw.Timeout != "" {
		d, err := time.ParseDuration(raw.Timeout)
		if err != nil || d <= 0 || d > maxReadyTimeout {
			b.addf(at.with("timeout"), "timeout must be a duration such as 30s, at most %s", maxReadyTimeout)
		}
		c.Timeout = d
	}
	return c
}

// checkDependencies requires a workspace's dependencies to name its other
// processes, without cycles.
func (b *builder) checkDependencies(at fieldPath, procs []domain.ProcessDefinition) {
	index := map[string]int{}
	for i, p := range procs {
		index[p.Name] = i
	}
	for i, p := range procs {
		for _, dep := range p.DependsOn {
			switch _, ok := index[dep]; {
			case dep == p.Name:
				b.addf(at.with("processes", i, "depends_on"), "%s cannot depend on itself", p.Name)
			case !ok:
				b.addf(at.with("processes", i, "depends_on"), "%s depends on %q, which is not a process of this workspace", p.Name, dep)
			}
		}
	}
	// Depth-first search for a cycle.
	state := make([]int, len(procs)) // 0 new, 1 on the path, 2 done
	var visit func(i int, path []string) bool
	visit = func(i int, path []string) bool {
		state[i] = 1
		path = append(path, procs[i].Name)
		for _, dep := range procs[i].DependsOn {
			j, ok := index[dep]
			if !ok || dep == procs[i].Name {
				continue
			}
			if state[j] == 1 {
				b.addf(at.with("processes", i, "depends_on"), "dependency cycle: %s", strings.Join(append(path, dep), " → "))
				return true
			}
			if state[j] == 0 && visit(j, path) {
				return true
			}
		}
		state[i] = 2
		return false
	}
	for i := range procs {
		if state[i] == 0 && visit(i, nil) {
			return
		}
	}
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

		b.checkEnv(at, rp.Env)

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
			DependsOn:  rp.DependsOn,
			Ready:      b.readyCheck(at.with("ready"), rp.Ready),
			Restart:    b.restartPolicy(at.with("restart"), rp.Restart, mode),
		})
	}
	return defs
}

// checkEnv checks the names and values of an env map.
func (b *builder) checkEnv(at fieldPath, env map[string]string) {
	for _, key := range slices.Sorted(maps.Keys(env)) {
		if key == "" || strings.ContainsAny(key, "=\x00") {
			b.addf(at.with("env", key), "invalid environment variable name %q", key)
		}
		b.checkNoNUL(at.with("env", key), env[key])
	}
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
			Env:            maps.Clone(ra.Env),
			Model:          ra.Model,
			PermissionMode: ra.PermissionMode,
			AllowedTools:   ra.AllowedTools,
			ProviderAgent:  ra.ProviderAgent,
			MaxBudgetUSD:   ra.MaxBudgetUSD,
			AutoStart:      ra.AutoStart != nil && *ra.AutoStart,
		}
		providers := agent.Providers()
		provider, ok := providers[ra.Provider]
		if ok && def.PermissionMode == "" {
			def.PermissionMode = provider.Info().DefaultPermissionMode()
		}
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
		b.checkEnv(at, ra.Env)
		b.checkNoNUL(at.with("model"), ra.Model)
		b.checkNoNUL(at.with("provider_agent"), ra.ProviderAgent)
		for j, tool := range ra.AllowedTools {
			b.checkNoNUL(at.with("allowed_tools", j), tool)
		}
		defs = append(defs, def)
	}
	return defs
}

// defaultPermissionMode is the permission mode of an agent that names none:
// its provider's most conservative one.
func defaultPermissionMode(provider string) string {
	if p, ok := agent.Providers()[provider]; ok {
		return p.Info().DefaultPermissionMode()
	}
	return ""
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
