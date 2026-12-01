// Package detect suggests processes from a project's own scripts: the
// scripts in package.json and the targets in a Makefile. It only reads
// files; it never runs anything.
package detect

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// maxFileSize bounds the files read, so a huge or odd file cannot stall the UI.
const maxFileSize = 1 << 20

// Scripts returns suggestions for a project directory, package.json scripts
// first, in the order they are written.
func Scripts(dir string) []app.ProcessSuggestion {
	return append(packageScripts(dir), makeTargets(dir)...)
}

func readSmall(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileSize {
		return nil, errors.New("file too large")
	}
	return data, nil
}

func packageScripts(dir string) []app.ProcessSuggestion {
	data, err := readSmall(filepath.Join(dir, "package.json"))
	if err != nil {
		return nil
	}
	names, bodies, manager := parsePackageJSON(data)
	if manager == "" {
		manager = lockfileManager(dir)
	}
	var list []app.ProcessSuggestion
	for i, name := range names {
		pname := processName(name)
		if pname == "" {
			continue
		}
		list = append(list, app.ProcessSuggestion{
			Spec:   app.ProcessSpec{Name: pname, Mode: domain.ModeManaged, Executable: manager, Args: []string{"run", name}},
			Source: "package.json",
			Detail: bodies[i],
		})
	}
	return list
}

// parsePackageJSON returns the scripts in file order and the package
// manager named in "packageManager", if any.
func parsePackageJSON(data []byte) (names, bodies []string, manager string) {
	var top map[string]json.RawMessage
	if json.Unmarshal(data, &top) != nil {
		return nil, nil, ""
	}
	var pm string
	if json.Unmarshal(top["packageManager"], &pm) == nil {
		name, _, _ := strings.Cut(pm, "@")
		switch name {
		case "npm", "pnpm", "yarn", "bun":
			manager = name
		}
	}
	raw, ok := top["scripts"]
	if !ok {
		return nil, nil, manager
	}
	// Decode token by token to keep the order the scripts are written in.
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, nil, manager
	}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			break
		}
		var body any
		if err := dec.Decode(&body); err != nil {
			break
		}
		key, ok1 := k.(string)
		s, ok2 := body.(string)
		if ok1 && ok2 {
			names = append(names, key)
			bodies = append(bodies, s)
		}
	}
	return names, bodies, manager
}

// lockfileManager finds the package manager from a lockfile in dir or, for a
// package in a monorepo, in a parent directory.
func lockfileManager(dir string) string {
	locks := []struct{ file, manager string }{
		{"pnpm-lock.yaml", "pnpm"}, {"yarn.lock", "yarn"}, {"bun.lockb", "bun"}, {"bun.lock", "bun"}, {"package-lock.json", "npm"},
	}
	for d, i := filepath.Clean(dir), 0; i < 5; d, i = filepath.Dir(d), i+1 {
		for _, l := range locks {
			if _, err := os.Stat(filepath.Join(d, l.file)); err == nil {
				return l.manager
			}
		}
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil || d == filepath.Dir(d) {
			break // the repository root, or the filesystem root
		}
	}
	return "npm"
}

var makeTarget = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_.-]*)\s*:([^=]|$)`)

func makeTargets(dir string) []app.ProcessSuggestion {
	var data []byte
	var file string
	for _, name := range []string{"GNUmakefile", "makefile", "Makefile"} {
		if d, err := readSmall(filepath.Join(dir, name)); err == nil {
			data, file = d, name
			break
		}
	}
	if data == nil {
		return nil
	}
	var list []app.ProcessSuggestion
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		m := makeTarget.FindStringSubmatch(sc.Text())
		if m == nil || seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		pname := processName(m[1])
		if pname == "" {
			continue
		}
		list = append(list, app.ProcessSuggestion{
			Spec:   app.ProcessSpec{Name: pname, Mode: domain.ModeManaged, Executable: "make", Args: []string{m[1]}},
			Source: file,
			Detail: "make " + m[1],
		})
	}
	return list
}

// processName turns a script name like "test:watch" into a valid process
// name, or "" if it cannot.
func processName(s string) string {
	s = strings.ToLower(s)
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		}
		return '-'
	}, s)
	s = strings.Trim(s, "-._")
	if len(s) > 63 {
		s = s[:63]
	}
	if domain.ValidateName(s) != nil {
		return ""
	}
	return s
}
