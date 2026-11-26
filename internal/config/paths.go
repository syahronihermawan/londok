package config

import (
	"fmt"
	"path/filepath"
	"strings"
)

// EnvConfigPath is the environment variable that overrides the config path.
const EnvConfigPath = "DEVDOCK_CONFIG"

// Locate determines the config file path. Precedence:
//
//  1. flagValue (the --config flag), if non-empty;
//  2. $DEVDOCK_CONFIG, if set;
//  3. $XDG_CONFIG_HOME/devdock/config.yaml, if XDG_CONFIG_HOME is absolute;
//  4. ~/.config/devdock/config.yaml.
//
// Locate does not check that the file exists.
func Locate(flagValue string, getenv func(string) string, homeDir func() (string, error)) (string, error) {
	if flagValue != "" {
		return resolveUserPath(flagValue, homeDir)
	}
	if v := getenv(EnvConfigPath); v != "" {
		return resolveUserPath(v, homeDir)
	}
	// The XDG spec says relative values must be ignored.
	if xdg := getenv("XDG_CONFIG_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "devdock", "config.yaml"), nil
	}
	home, err := homeDir()
	if err != nil {
		return "", fmt.Errorf("determine config path: %w (use --config or %s)", err, EnvConfigPath)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("determine config path: home directory %q is not absolute (use --config or %s)", home, EnvConfigPath)
	}
	return filepath.Join(home, ".config", "devdock", "config.yaml"), nil
}

// resolveUserPath expands ~ and makes p absolute relative to the current directory.
func resolveUserPath(p string, homeDir func() (string, error)) (string, error) {
	expanded, err := expandHome(p, homeDir)
	if err != nil {
		return "", err
	}
	return filepath.Abs(expanded)
}

// expandHome expands a leading "~" or "~/". Other forms such as "~user" are
// rejected rather than passed through, because they look like home paths but
// would silently be treated as relative directory names.
func expandHome(p string, homeDir func() (string, error)) (string, error) {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		if strings.HasPrefix(p, "~") {
			return "", fmt.Errorf("cannot expand %q: only ~ and ~/ are supported", p)
		}
		return p, nil
	}
	home, err := homeDir()
	if err != nil {
		return "", fmt.Errorf("cannot expand %q: %w", p, err)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("cannot expand %q: home directory %q is not absolute", p, home)
	}
	return filepath.Join(home, p[1:]), nil
}

// StateDir returns DevDock's directory for runtime state such as logs:
// $XDG_STATE_HOME/devdock if XDG_STATE_HOME is absolute, otherwise
// ~/.local/state/devdock. It does not create the directory.
func StateDir(getenv func(string) string, homeDir func() (string, error)) (string, error) {
	if xdg := getenv("XDG_STATE_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "devdock"), nil
	}
	home, err := homeDir()
	if err != nil {
		return "", fmt.Errorf("determine state directory: %w", err)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("determine state directory: home directory %q is not absolute", home)
	}
	return filepath.Join(home, ".local", "state", "devdock"), nil
}

// DataDir returns DevDock's directory for durable user data such as tasks:
// $XDG_DATA_HOME/devdock if XDG_DATA_HOME is absolute, otherwise
// ~/.local/share/devdock. It does not create the directory.
func DataDir(getenv func(string) string, homeDir func() (string, error)) (string, error) {
	if xdg := getenv("XDG_DATA_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "devdock"), nil
	}
	home, err := homeDir()
	if err != nil {
		return "", fmt.Errorf("determine data directory: %w", err)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("determine data directory: home directory %q is not absolute", home)
	}
	return filepath.Join(home, ".local", "share", "devdock"), nil
}

// RuntimeDir returns the directory for the daemon's socket:
// $XDG_RUNTIME_DIR/devdock if XDG_RUNTIME_DIR is absolute (it is private to
// the user and cleared at logout), otherwise "run" in the state directory.
// It does not create the directory.
func RuntimeDir(getenv func(string) string, homeDir func() (string, error)) (string, error) {
	if xdg := getenv("XDG_RUNTIME_DIR"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "devdock"), nil
	}
	state, err := StateDir(getenv, homeDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(state, "run"), nil
}
