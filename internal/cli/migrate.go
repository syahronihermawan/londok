package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/syahronihermawan/londok/internal/config"
	"github.com/syahronihermawan/londok/internal/daemon"
)

// legacyName is the name Londok had before (ADR-032). Its configuration,
// state, and data directories are moved to Londok's once, the first time a
// command runs.
const legacyName = "devdock"

// legacyDatabase is the task database's name before the rename.
const legacyDatabase = legacyName + ".db"

// migrateLegacy moves DevDock's directories to Londok's, unless a DevDock
// daemon still runs from them. A directory Londok already has is left
// alone, with a warning, so nothing is overwritten.
func (a *program) migrateLegacy(errOut io.Writer) error {
	defaultConfig, err := config.Locate("", func(k string) string {
		if k == config.EnvConfigPath {
			return ""
		}
		return a.getenv(k)
	}, a.homeDir)
	if err != nil {
		return err
	}
	state, err := config.StateDir(a.getenv, a.homeDir)
	if err != nil {
		return err
	}
	data, err := config.DataDir(a.getenv, a.homeDir)
	if err != nil {
		return err
	}
	runtime, err := config.RuntimeDir(a.getenv, a.homeDir)
	if err != nil {
		return err
	}
	legacy := func(dir string) string { return filepath.Join(filepath.Dir(dir), legacyName) }
	moves := [][2]string{
		{legacy(filepath.Dir(defaultConfig)), filepath.Dir(defaultConfig)},
		{legacy(state), state},
		{legacy(data), data},
	}
	var pending [][2]string
	for _, m := range moves {
		if exists(m[0]) {
			pending = append(pending, m)
		}
	}
	if len(pending) == 0 {
		return nil
	}

	// A DevDock daemon still serving from the old directories would be left
	// running, unreachable; it is stopped with DevDock first.
	for _, dir := range []string{legacy(runtime), filepath.Join(legacy(state), "run")} {
		held, err := daemon.HeldLocks(dir)
		if err != nil {
			return err
		}
		if len(held) > 0 {
			return fmt.Errorf("a DevDock daemon still runs (%s): stop it with 'devdock daemon stop', then run londok again to move DevDock's files to Londok's", held[0])
		}
	}

	for _, m := range pending {
		from, to := m[0], m[1]
		if exists(to) {
			fmt.Fprintf(errOut, "londok: %s is left as it was: %s exists already (Londok was called DevDock)\n", from, to)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		if err := os.Rename(from, to); err != nil {
			return fmt.Errorf("move %s to %s: %w; move it by hand", from, to, err)
		}
		fmt.Fprintf(errOut, "londok: moved %s to %s (Londok was called DevDock)\n", from, to)
		if to == data {
			if err := renameDatabase(data); err != nil {
				return err
			}
		}
	}
	return nil
}

// renameDatabase gives the task database, and SQLite's files beside it,
// Londok's name.
func renameDatabase(dir string) error {
	if exists(filepath.Join(dir, DatabaseFile)) {
		return nil
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		err := os.Rename(filepath.Join(dir, legacyDatabase+suffix), filepath.Join(dir, DatabaseFile+suffix))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("rename the task database: %w", err)
		}
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
