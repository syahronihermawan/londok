package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

func run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = Execute(context.Background(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// writeConfig writes a config whose project root, working directory, and
// executable all exist, so doctor passes on Linux.
func writeConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "app")
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "server"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `version: 1
projects:
  - name: app
    path: ` + root + `
    workspaces:
      - name: dev
        processes:
          - name: web
            mode: interactive
            executable: ./bin/server
            args: ["--port", "8080"]
            env:
              SECRET_TOKEN: hunter2
          - name: tests
            mode: managed
            executable: ./bin/server
            auto_start: false
      - name: ci
        processes:
          - name: check
            mode: managed
            executable: ./bin/server
`
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"--help"}, {"project"}, {"workspace", "--help"}} {
		code, out, _ := run(t, args...)
		if code != ExitOK || !strings.Contains(out, "Usage:") {
			t.Errorf("devdock %v: code=%d, output missing usage:\n%s", args, code, out)
		}
	}
}

func TestUsageErrors(t *testing.T) {
	tests := [][]string{
		{"bogus"},
		{"project", "bogus"},
		{"--no-such-flag"},
		{"version", "extra"},
		{"project", "inspect"},
		{"workspace", "list", "a", "b"},
	}
	for _, args := range tests {
		code, _, errOut := run(t, args...)
		if code != ExitUsage {
			t.Errorf("devdock %v: code=%d, want %d", args, code, ExitUsage)
		}
		if !strings.Contains(errOut, "--help' for usage") {
			t.Errorf("devdock %v: stderr missing usage hint: %q", args, errOut)
		}
	}
}

func TestVersion(t *testing.T) {
	code, out, _ := run(t, "version")
	if code != ExitOK || !strings.HasPrefix(out, "devdock ") {
		t.Fatalf("version: code=%d out=%q", code, out)
	}
}

func TestVersionString(t *testing.T) {
	info := &debug.BuildInfo{
		Main: debug.Module{Version: "(devel)"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "0123456789abcdef"},
			{Key: "vcs.modified", Value: "true"},
		},
	}
	tests := []struct {
		ldflags string
		info    *debug.BuildInfo
		prefix  string
	}{
		{"v1.2.3", info, "devdock v1.2.3 (0123456789ab, modified) "},
		{"", info, "devdock dev (0123456789ab, modified) "},
		{"", &debug.BuildInfo{Main: debug.Module{Version: "v0.4.0"}}, "devdock v0.4.0 go"},
		{"", nil, "devdock dev go"},
	}
	for _, tt := range tests {
		if got := versionString(tt.ldflags, tt.info); !strings.HasPrefix(got, tt.prefix) {
			t.Errorf("versionString(%q) = %q, want prefix %q", tt.ldflags, got, tt.prefix)
		}
	}
}

func TestDoctor(t *testing.T) {
	t.Run("passing", func(t *testing.T) {
		code, out, _ := run(t, "--config", writeConfig(t), "doctor")
		if code != ExitOK {
			t.Fatalf("code=%d, want 0:\n%s", code, out)
		}
		if !strings.Contains(out, "[ok  ] process app/dev/web: executable: ") || !strings.Contains(out, "0 failures") {
			t.Errorf("unexpected output:\n%s", out)
		}
	})

	t.Run("invalid config", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("version: 1\nprojects:\n  - name: Bad\n    path: rel\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, _ := run(t, "--config", path, "doctor")
		if code != ExitFailure {
			t.Fatalf("code=%d, want 1", code)
		}
		for _, want := range []string{"[fail] config: invalid config", "line 3: projects[0].name", "line 4: projects[0].path"} {
			if !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("missing config", func(t *testing.T) {
		code, out, _ := run(t, "--config", filepath.Join(t.TempDir(), "none.yaml"), "doctor")
		if code != ExitFailure || !strings.Contains(out, "config file not found") {
			t.Fatalf("code=%d out=\n%s", code, out)
		}
	})
}

func TestProjectList(t *testing.T) {
	code, out, _ := run(t, "--config", writeConfig(t), "project", "list")
	if code != ExitOK {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "NAME") || !strings.Contains(out, "app ") {
		t.Errorf("unexpected output:\n%s", out)
	}
}

func TestProjectListEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := run(t, "--config", path, "project", "list")
	if code != ExitOK || !strings.Contains(out, "No projects configured") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestProjectInspect(t *testing.T) {
	path := writeConfig(t)
	code, out, _ := run(t, "--config", path, "project", "inspect", "app")
	if code != ExitOK {
		t.Fatalf("code=%d", code)
	}
	root := filepath.Join(filepath.Dir(path), "app")
	for _, want := range []string{
		"Root:    " + root,
		"Workspace dev",
		"working_dir: " + root,
		`args:        "--port" "8080"`,
		"SECRET_TOKEN (values hidden)",
		"auto_start:  false",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "hunter2") {
		t.Error("inspect must not print environment values")
	}

	code, _, errOut := run(t, "--config", path, "project", "inspect", "nope")
	if code != ExitFailure || !strings.Contains(errOut, `project "nope" not found`) {
		t.Errorf("unknown project: code=%d stderr=%q", code, errOut)
	}
}

func TestWorkspaceList(t *testing.T) {
	path := writeConfig(t)
	code, out, _ := run(t, "--config", path, "workspace", "list", "app")
	if code != ExitOK {
		t.Fatalf("code=%d", code)
	}
	for _, want := range []string{"PROJECT", "web, tests", "ci"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if code, _, _ := run(t, "--config", path, "workspace", "list", "nope"); code != ExitFailure {
		t.Errorf("unknown project: code=%d, want 1", code)
	}
}

func TestInvalidConfigFailsReadCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("version: 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := run(t, "--config", path, "project", "list")
	if code != ExitFailure || !strings.Contains(errOut, "unsupported version 3") {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
}
