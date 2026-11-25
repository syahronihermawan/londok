package detect

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func summary(t *testing.T, dir string) string {
	t.Helper()
	var lines []string
	for _, s := range Scripts(dir) {
		lines = append(lines, s.Spec.Name+": "+s.Spec.Executable+" "+strings.Join(s.Spec.Args, " ")+" ("+s.Source+": "+s.Detail+")")
	}
	return strings.Join(lines, "\n")
}

func TestPackageScripts(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "package.json", `{
  "name": "hr",
  "scripts": {
    "dev": "vite --port 5007",
    "test": "vitest run",
    "test:watch": "vitest",
    "lint": "eslint ."
  }
}`)
	write(t, dir, "pnpm-lock.yaml", "")
	want := `dev: pnpm run dev (package.json: vite --port 5007)
test: pnpm run test (package.json: vitest run)
test-watch: pnpm run test:watch (package.json: vitest)
lint: pnpm run lint (package.json: eslint .)`
	if got := summary(t, dir); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestPackageManager(t *testing.T) {
	for _, tc := range []struct {
		files        map[string]string
		parent, want string
	}{
		{map[string]string{"yarn.lock": ""}, "", "yarn"},
		{map[string]string{"bun.lock": ""}, "", "bun"},
		{map[string]string{"package-lock.json": "{}"}, "", "npm"},
		{nil, "", "npm"},
		{nil, "pnpm-lock.yaml", "pnpm"}, // a package in a monorepo
		{map[string]string{"yarn.lock": "", "package.json": `{"packageManager":"pnpm@9.1.0","scripts":{"x":"y"}}`}, "", "pnpm"},
	} {
		root := t.TempDir()
		dir := filepath.Join(root, "packages", "app")
		os.MkdirAll(dir, 0o755)
		if tc.parent != "" {
			write(t, root, tc.parent, "")
		}
		if _, ok := tc.files["package.json"]; !ok {
			write(t, dir, "package.json", `{"scripts":{"x":"y"}}`)
		}
		for name, content := range tc.files {
			write(t, dir, name, content)
		}
		s := Scripts(dir)
		if len(s) != 1 || s[0].Spec.Executable != tc.want {
			t.Errorf("%v %q: %+v, want %s", tc.files, tc.parent, s, tc.want)
		}
	}
}

func TestMakeTargets(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "Makefile", `.PHONY: build test
VERSION := 1.0
CC = gcc
build: deps
	go build ./...
test:
	go test ./...
%.o: %.c
	$(CC) -c $<
build:
release-v2.1: build
`)
	want := `build: make build (Makefile: make build)
test: make test (Makefile: make test)
release-v2.1: make release-v2.1 (Makefile: make release-v2.1)`
	if got := summary(t, dir); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestOddFiles(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "package.json", `{"scripts": {"Build:Prod": "x", "!!!": "y", "n": 3}}`)
	if s := Scripts(dir); len(s) != 1 || s[0].Spec.Name != "build-prod" || !slices.Equal(s[0].Spec.Args, []string{"run", "Build:Prod"}) {
		t.Errorf("odd names: %+v", s)
	}
	write(t, dir, "package.json", `not json`)
	if s := Scripts(dir); len(s) != 0 {
		t.Errorf("invalid json: %+v", s)
	}
	write(t, dir, "package.json", `{"x":"`+strings.Repeat("a", maxFileSize)+`"}`)
	if s := Scripts(dir); len(s) != 0 {
		t.Errorf("huge file: %+v", s)
	}
	if s := Scripts(filepath.Join(dir, "missing")); len(s) != 0 {
		t.Errorf("missing dir: %+v", s)
	}
}
