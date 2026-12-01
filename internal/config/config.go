// Package config locates, parses, validates, and normalizes the Londok
// configuration file into domain types.
//
// Validation here is structural only: it never touches the filesystem beyond
// reading the config file and never resolves executables. Environmental
// checks (paths exist, executables resolve) belong to the doctor and to
// pre-launch checks.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"go.yaml.in/yaml/v3"

	"github.com/syahronihermawan/londok/internal/domain"
)

// SupportedVersion is the only configuration schema version this build accepts.
const SupportedVersion = 1

// Orchestration limits.
const (
	DefaultMaxAgents = 2
	maxMaxAgents     = 16
)

// Orchestration configures multi-agent runs.
type Orchestration struct {
	// MaxAgents bounds the agent sessions a run keeps going at once.
	MaxAgents int
}

// UI themes and notification styles.
const (
	ThemeAuto  = "auto"
	ThemeDark  = "dark"
	ThemeLight = "light"

	NotifyBell    = "bell"
	NotifyDesktop = "desktop"
	NotifyBoth    = "both"
	NotifyOff     = "off"
)

// UI configures the interactive UI.
type UI struct {
	// Theme is auto (from the terminal's background), dark, or light.
	Theme string
	Mouse bool
	// Notify is how Londok draws attention: bell, desktop, both, or off.
	Notify string
}

// DefaultUI is the UI configuration when the file has none.
var DefaultUI = UI{Theme: ThemeAuto, Mouse: true, Notify: NotifyBoth}

// Config is a loaded, validated, and normalized configuration.
type Config struct {
	// Path is the file the configuration was loaded from.
	Path          string
	Version       int
	Projects      []domain.Project
	Orchestration Orchestration
	UI            UI
}

// Project returns the project with the given name.
func (c *Config) Project(name string) (domain.Project, bool) {
	for _, p := range c.Projects {
		if p.Name == name {
			return p, true
		}
	}
	return domain.Project{}, false
}

// Load reads and parses the configuration file at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("config file not found at %s (create it from configs/config.example.yaml, or use --config or %s): %w", path, EnvConfigPath, err)
		}
		return nil, fmt.Errorf("read config: %w", err)
	}
	return Parse(path, data, os.UserHomeDir)
}

// Parse validates and normalizes configuration data. source names the data in
// error messages. homeDir is used to expand ~ in paths.
//
// All detectable problems are reported together in a *ValidationError.
func Parse(source string, data []byte, homeDir func() (string, error)) (*Config, error) {
	invalid := func(problems ...Problem) error {
		return &ValidationError{Source: source, Problems: problems}
	}

	root, problems := parseDocument(data)
	if len(problems) > 0 {
		return nil, invalid(problems...)
	}

	// Check the version before strict decoding so a future schema reports
	// "unsupported version" rather than a list of unknown fields.
	var head struct {
		Version *int `yaml:"version"`
	}
	if err := root.Decode(&head); err != nil {
		return nil, invalid(yamlProblems(err)...)
	}
	if head.Version == nil {
		return nil, invalid(Problem{Line: root.Line, Field: "version", Message: fmt.Sprintf("version is required (supported: %d)", SupportedVersion)})
	}
	if *head.Version != SupportedVersion {
		return nil, invalid(Problem{
			Line:    lineAt(root, "version"),
			Field:   "version",
			Message: fmt.Sprintf("unsupported version %d (supported: %d)", *head.Version, SupportedVersion),
		})
	}

	var raw rawConfig
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil {
		return nil, invalid(yamlProblems(err)...)
	}

	b := builder{root: root, homeDir: homeDir}
	projects := b.projects(raw.Projects)
	orch := Orchestration{MaxAgents: DefaultMaxAgents}
	if n := raw.Orchestration.MaxAgents; n != nil {
		if *n < 1 || *n > maxMaxAgents {
			b.addf(fieldPath{"orchestration", "max_agents"}, "max_agents must be between 1 and %d", maxMaxAgents)
		}
		orch.MaxAgents = *n
	}
	ui := DefaultUI
	switch raw.UI.Theme {
	case "":
	case ThemeAuto, ThemeDark, ThemeLight:
		ui.Theme = raw.UI.Theme
	default:
		b.addf(fieldPath{"ui", "theme"}, "unsupported theme %q (expected %s, %s, or %s)", raw.UI.Theme, ThemeAuto, ThemeDark, ThemeLight)
	}
	switch raw.UI.Notify {
	case "":
	case NotifyBell, NotifyDesktop, NotifyBoth, NotifyOff:
		ui.Notify = raw.UI.Notify
	default:
		b.addf(fieldPath{"ui", "notify"}, "unsupported notify %q (expected %s, %s, %s, or %s)", raw.UI.Notify, NotifyBell, NotifyDesktop, NotifyBoth, NotifyOff)
	}
	if raw.UI.Mouse != nil {
		ui.Mouse = *raw.UI.Mouse
	}
	if len(b.problems) > 0 {
		return nil, invalid(b.problems...)
	}
	return &Config{Path: source, Version: raw.Version, Projects: projects, Orchestration: orch, UI: ui}, nil
}

// parseDocument parses data as exactly one YAML document whose top level is a
// mapping, and returns that mapping node.
func parseDocument(data []byte) (*yaml.Node, []Problem) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, []Problem{{Message: "config is empty; expected at least a version"}}
		}
		return nil, yamlProblems(err)
	}
	var extra yaml.Node
	switch err := dec.Decode(&extra); {
	case errors.Is(err, io.EOF):
	case err != nil:
		return nil, yamlProblems(err)
	default:
		return nil, []Problem{{Line: extra.Line, Message: "multiple YAML documents are not supported"}}
	}
	if len(doc.Content) == 0 {
		return nil, []Problem{{Message: "config is empty; expected at least a version"}}
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, []Problem{{Line: root.Line, Message: "top level must be a mapping with version and projects"}}
	}
	return root, nil
}
