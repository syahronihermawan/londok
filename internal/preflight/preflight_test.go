package preflight

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckDir(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckDir(dir); err != nil {
		t.Errorf("CheckDir(dir) = %v", err)
	}
	if err := CheckDir(file); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Errorf("CheckDir(file) = %v", err)
	}
	if err := CheckDir(filepath.Join(dir, "nope")); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("CheckDir(missing) = %v", err)
	}
}

func TestResolveExecutable(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "run"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plain"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	lookPath := func(name string) (string, error) {
		if name == "go" {
			return "/usr/bin/go", nil
		}
		return "", errors.New("not found")
	}

	tests := []struct {
		exe     string
		want    string
		wantErr string
	}{
		{"go", "/usr/bin/go", ""},
		{"pnpm", "", "not found"},
		{"./run", filepath.Join(dir, "run"), ""},
		{filepath.Join(dir, "run"), filepath.Join(dir, "run"), ""},
		{"./plain", "", "is not executable"},
		{"./missing", "", "does not exist"},
		{"../" + filepath.Base(dir), "", "is a directory"},
	}
	for _, tt := range tests {
		got, err := ResolveExecutable(tt.exe, dir, lookPath)
		if tt.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("ResolveExecutable(%q) error = %v, want containing %q", tt.exe, err, tt.wantErr)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("ResolveExecutable(%q) = %q, %v; want %q", tt.exe, got, err, tt.want)
		}
	}
}
