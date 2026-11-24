// Package preflight checks that a process can be launched on this machine:
// its working directory exists and its executable resolves. The doctor and
// the workspace use cases share these checks so they cannot disagree.
package preflight

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CheckDir reports whether path exists and is a directory.
func CheckDir(path string) error {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%s does not exist", path)
	case err != nil:
		return err
	case !info.IsDir():
		return fmt.Errorf("%s is not a directory", path)
	}
	return nil
}

// ResolveExecutable returns the path os/exec will run for executable when
// started from workingDir. A name containing a slash is a path, relative to
// workingDir unless absolute; any other name is looked up with lookPath,
// which searches DevDock's own PATH.
func ResolveExecutable(executable, workingDir string, lookPath func(string) (string, error)) (string, error) {
	if !strings.Contains(executable, "/") {
		return lookPath(executable)
	}
	path := executable
	if !filepath.IsAbs(path) {
		path = filepath.Join(workingDir, path)
	}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("%s does not exist", path)
	case err != nil:
		return "", err
	case info.IsDir():
		return "", fmt.Errorf("%s is a directory", path)
	case info.Mode().Perm()&0o111 == 0:
		return "", fmt.Errorf("%s is not executable", path)
	}
	return path, nil
}
