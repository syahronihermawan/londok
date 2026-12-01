package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syahronihermawan/londok/internal/daemon"
)

// legacyHome points the XDG directories at a fresh temporary home and puts
// DevDock's files in it: a configuration, state, and a task database.
func legacyHome(t *testing.T) (root string) {
	t.Helper()
	root = t.TempDir()
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR"} {
		t.Setenv(v, filepath.Join(root, v))
	}
	write := func(path, content string) {
		t.Helper()
		os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "XDG_CONFIG_HOME", "devdock", "config.yaml"), "version: 1\nprojects: []\n")
	write(filepath.Join(root, "XDG_STATE_HOME", "devdock", "daemon.log"), "old log\n")
	write(filepath.Join(root, "XDG_DATA_HOME", "devdock", "devdock.db"), "db")
	write(filepath.Join(root, "XDG_DATA_HOME", "devdock", "devdock.db-wal"), "wal")
	return root
}

// DevDock's directories become Londok's on the first command, once.
func TestMigrateLegacy(t *testing.T) {
	root := legacyHome(t)
	code, out, errOut := run(t, "project", "list")
	if code != ExitOK {
		t.Fatalf("project list: %d\n%s%s", code, out, errOut)
	}
	for _, want := range []string{
		"moved " + filepath.Join(root, "XDG_CONFIG_HOME", "devdock") + " to " + filepath.Join(root, "XDG_CONFIG_HOME", "londok"),
		"moved " + filepath.Join(root, "XDG_STATE_HOME", "devdock"),
		"moved " + filepath.Join(root, "XDG_DATA_HOME", "devdock"),
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("missing %q:\n%s", want, errOut)
		}
	}
	for _, path := range []string{
		filepath.Join(root, "XDG_CONFIG_HOME", "londok", "config.yaml"),
		filepath.Join(root, "XDG_STATE_HOME", "londok", "daemon.log"),
		filepath.Join(root, "XDG_DATA_HOME", "londok", "londok.db"),
		filepath.Join(root, "XDG_DATA_HOME", "londok", "londok.db-wal"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("not moved: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "XDG_CONFIG_HOME", "devdock")); !os.IsNotExist(err) {
		t.Errorf("the old directory is still there: %v", err)
	}
	if code, _, errOut := run(t, "project", "list"); code != ExitOK || strings.Contains(errOut, "moved") {
		t.Errorf("second run: %d %s", code, errOut)
	}
}

// A directory Londok has already is never overwritten.
func TestMigrateLegacyKeepsNewer(t *testing.T) {
	root := legacyHome(t)
	newer := filepath.Join(root, "XDG_CONFIG_HOME", "londok", "config.yaml")
	os.MkdirAll(filepath.Dir(newer), 0o700)
	os.WriteFile(newer, []byte("version: 1\nprojects: []\n# newer\n"), 0o600)
	_, _, errOut := run(t, "project", "list")
	if !strings.Contains(errOut, "is left as it was") || !strings.Contains(errOut, "moved "+filepath.Join(root, "XDG_DATA_HOME", "devdock")) {
		t.Errorf("stderr:\n%s", errOut)
	}
	if data, _ := os.ReadFile(newer); !strings.Contains(string(data), "# newer") {
		t.Errorf("the newer configuration was overwritten:\n%s", data)
	}
	if _, err := os.Stat(filepath.Join(root, "XDG_CONFIG_HOME", "devdock", "config.yaml")); err != nil {
		t.Errorf("the old configuration is gone: %v", err)
	}
}

// Nothing moves while a DevDock daemon still runs from the old directories.
func TestMigrateLegacyWaitsForOldDaemon(t *testing.T) {
	root := legacyHome(t)
	l, err := daemon.Listen(filepath.Join(root, "XDG_RUNTIME_DIR", "devdock", "x.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	code, _, errOut := run(t, "project", "list")
	if code == ExitOK || !strings.Contains(errOut, "a DevDock daemon still runs") || !strings.Contains(errOut, "devdock daemon stop") {
		t.Errorf("with the old daemon: %d %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(root, "XDG_CONFIG_HOME", "devdock", "config.yaml")); err != nil {
		t.Errorf("moved while the old daemon runs: %v", err)
	}
	l.Close()
	if code, _, errOut := run(t, "project", "list"); code != ExitOK || !strings.Contains(errOut, "moved") {
		t.Errorf("after the old daemon stopped: %d %s", code, errOut)
	}
}
