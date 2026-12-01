// Package doctor runs environmental diagnostics: whether the platform is
// supported and whether configured paths and executables exist on this
// machine. Structural config validation lives in the config package.
package doctor

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/syahronihermawan/londok/internal/agent"
	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/config"
	"github.com/syahronihermawan/londok/internal/domain"
	"github.com/syahronihermawan/londok/internal/git"
	"github.com/syahronihermawan/londok/internal/preflight"
)

// Status is the outcome of a single check.
type Status int

const (
	OK Status = iota
	Warn
	Fail
)

func (s Status) String() string {
	switch s {
	case OK:
		return "ok"
	case Warn:
		return "warn"
	case Fail:
		return "fail"
	default:
		return fmt.Sprintf("Status(%d)", int(s))
	}
}

// Result is the outcome of one diagnostic check.
type Result struct {
	Check  string
	Status Status
	Detail string
}

// Checker runs diagnostics. Its fields allow tests to substitute the platform
// and executable lookup.
type Checker struct {
	GOOS     string
	GOARCH   string
	LookPath func(file string) (string, error)
	// Providers are the supported agent providers by name.
	Providers map[string]app.AgentProvider
	// Version returns an executable's version string.
	Version func(path string) (string, error)
	// RepoRoot finds the Git repository containing a directory; nil skips
	// the Git checks.
	RepoRoot func(dir string) (string, error)
	// ProviderAgents lists a provider's own agents; nil skips the check.
	ProviderAgents func(l app.ProviderAgentLister, executable string, def domain.AgentDefinition) ([]string, error)
}

// New returns a Checker for the current machine.
func New() Checker {
	return Checker{
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, LookPath: exec.LookPath,
		Providers: agent.Providers(), Version: commandVersion,
		RepoRoot: func(dir string) (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return git.Git{}.RepoRoot(ctx, dir)
		},
		ProviderAgents: func(l app.ProviderAgentLister, executable string, def domain.AgentDefinition) ([]string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return l.ProviderAgents(ctx, executable, def)
		},
	}
}

// commandVersion runs "<path> --version" and returns its first output line.
func commandVersion(path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return "", err
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return first, nil
}

// Failed reports whether any result failed.
func Failed(results []Result) bool {
	for _, r := range results {
		if r.Status == Fail {
			return true
		}
	}
	return false
}

// Run checks the platform, the result of loading the configuration, and every
// configured project, working directory, and executable. cfg must be non-nil
// when loadErr is nil.
func (c Checker) Run(cfg *config.Config, loadErr error) []Result {
	results := []Result{c.platform()}
	if loadErr != nil {
		return append(results, Result{Check: "config", Status: Fail, Detail: loadErr.Error()})
	}
	if len(cfg.Projects) == 0 {
		return append(results, Result{Check: "config", Status: Warn, Detail: fmt.Sprintf("%s is valid but defines no projects", cfg.Path)})
	}
	results = append(results, Result{
		Check:  "config",
		Status: OK,
		Detail: fmt.Sprintf("%s (version %d, projects: %d)", cfg.Path, cfg.Version, len(cfg.Projects)),
	})
	results = append(results, c.gitResults(cfg)...)
	for _, p := range cfg.Projects {
		results = append(results, c.project(p)...)
	}
	return results
}

// gitResults checks git and whether each project is in a repository, which
// task worktrees need. Neither is required for anything else, so problems
// are warnings.
func (c Checker) gitResults(cfg *config.Config) []Result {
	if c.RepoRoot == nil {
		return nil
	}
	path, err := c.LookPath("git")
	if err != nil {
		return []Result{{Check: "git", Status: Warn, Detail: "git not found; task worktrees are unavailable"}}
	}
	r := Result{Check: "git", Status: OK, Detail: path}
	if c.Version != nil {
		if v, err := c.Version(path); err == nil {
			r.Detail += " (" + v + ")"
		}
	}
	results := []Result{r}
	for _, p := range cfg.Projects {
		check := "project " + p.Name + ": git"
		if repo, err := c.RepoRoot(p.RootPath); err != nil {
			results = append(results, Result{Check: check, Status: Warn, Detail: "not a Git repository; task worktrees are unavailable"})
		} else {
			results = append(results, Result{Check: check, Status: OK, Detail: repo})
		}
	}
	return results
}

func (c Checker) platform() Result {
	detail := c.GOOS + "/" + c.GOARCH
	if c.GOOS != "linux" {
		return Result{Check: "platform", Status: Warn, Detail: detail + " is untested; Linux is the only supported platform"}
	}
	return Result{Check: "platform", Status: OK, Detail: detail}
}

func (c Checker) project(p domain.Project) []Result {
	results := []Result{dirResult("project "+p.Name+": root", p.RootPath)}
	for _, w := range p.Workspaces {
		for _, def := range w.Processes {
			prefix := "process " + p.Name + "/" + w.Name + "/" + def.Name
			results = append(results,
				dirResult(prefix+": working_dir", def.WorkingDir),
				c.executable(prefix+": executable", def),
			)
		}
		for _, def := range w.Agents {
			prefix := "agent " + p.Name + "/" + w.Name + "/" + def.Name
			results = append(results, dirResult(prefix+": working_dir", def.WorkingDir))
			results = append(results, c.agent(prefix, def)...)
			if def.Mode != domain.ModeHeadless || def.MaxBudgetUSD > 0 {
				continue
			}
			detail := "headless agent has no max_budget_usd; a run's spend is not capped"
			if p, ok := c.Providers[def.Provider]; ok && !p.Info().Budget {
				detail = def.Provider + " cannot cap a headless run's spend"
			}
			results = append(results, Result{Check: prefix + ": budget", Status: Warn, Detail: detail})
		}
	}
	return results
}

// agent checks that the provider's executable resolves and reports its
// version, warning when it differs from the version Londok was verified with.
func (c Checker) agent(prefix string, def domain.AgentDefinition) []Result {
	provider, ok := c.Providers[def.Provider]
	if !ok {
		return []Result{{Check: prefix + ": provider", Status: Fail, Detail: fmt.Sprintf("provider %q is not supported", def.Provider)}}
	}
	exe := c.executable(prefix+": "+def.Provider, domain.ProcessDefinition{Executable: provider.Executable(), WorkingDir: def.WorkingDir})
	if exe.Status != OK || c.Version == nil {
		return []Result{exe}
	}
	path := exe.Detail
	version, err := c.Version(path)
	if err != nil {
		exe.Status, exe.Detail = Warn, fmt.Sprintf("%s: cannot read version: %v", exe.Detail, err)
		return []Result{exe}
	}
	exe.Detail = exe.Detail + " (" + version + ")"
	if v, ok := provider.(interface{ VerifiedVersion() string }); ok && !strings.Contains(version, v.VerifiedVersion()) {
		exe.Status = Warn
		exe.Detail += fmt.Sprintf("; agent state tracking was verified with %s, so some states may show as unknown", v.VerifiedVersion())
	}
	return append([]Result{exe}, c.providerAgent(prefix, def, provider, path)...)
}

// providerAgent checks that the provider has the agent a definition chose.
func (c Checker) providerAgent(prefix string, def domain.AgentDefinition, provider app.AgentProvider, exe string) []Result {
	lister, ok := provider.(app.ProviderAgentLister)
	name := def.ProviderAgent
	if name == "" {
		name = provider.Info().DefaultAgent
	}
	if !ok || name == "" || c.ProviderAgents == nil {
		return nil
	}
	check := prefix + ": provider_agent"
	names, err := c.ProviderAgents(lister, exe, def)
	switch {
	case err != nil:
		return []Result{{Check: check, Status: Warn, Detail: fmt.Sprintf("cannot list %s agents: %v", def.Provider, err)}}
	case !slices.Contains(names, name):
		return []Result{{Check: check, Status: Fail, Detail: fmt.Sprintf("%q is not one of the %s agents in %s (%s)", name, def.Provider, def.WorkingDir, strings.Join(names, ", "))}}
	}
	return []Result{{Check: check, Status: OK, Detail: name}}
}

// dirResult checks that path exists and is a directory, always showing the
// resolved absolute path.
func dirResult(check, path string) Result {
	if err := preflight.CheckDir(path); err != nil {
		return Result{Check: check, Status: Fail, Detail: err.Error()}
	}
	return Result{Check: check, Status: OK, Detail: path}
}

// executable resolves an executable the same way a launch will.
func (c Checker) executable(check string, def domain.ProcessDefinition) Result {
	path, err := preflight.ResolveExecutable(def.Executable, def.WorkingDir, c.LookPath)
	if err != nil {
		detail := err.Error()
		if _, ok := def.Env["PATH"]; ok && !strings.Contains(def.Executable, "/") {
			detail += " (lookup uses Londok's PATH, not the process env override)"
		}
		return Result{Check: check, Status: Fail, Detail: detail}
	}
	return Result{Check: check, Status: OK, Detail: path}
}
