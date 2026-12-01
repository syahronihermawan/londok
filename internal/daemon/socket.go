package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// ErrRunning is returned by Listen when another daemon serves the same
// configuration.
var ErrRunning = errors.New("a Londok daemon is already running for this configuration")

// SocketPath is where the daemon for a configuration file listens: one
// daemon per configuration, in dir (normally $XDG_RUNTIME_DIR/londok). The
// name is a hash of the configuration's path, which keeps it short enough
// for a Unix socket.
func SocketPath(dir, configPath string) string {
	sum := sha256.Sum256([]byte(configPath))
	return filepath.Join(dir, hex.EncodeToString(sum[:8])+".sock")
}

// Listener is a daemon's socket and the lock that makes it the only daemon
// for its configuration.
type Listener struct {
	net.Listener
	path string
	lock *os.File
}

// Listen takes the lock for path and listens on it. The directory is
// created with mode 0700 and the socket gets 0600, so only this user can
// connect.
func Listen(path string) (*Listener, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the daemon's directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the daemon's lock: %w", err)
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrRunning
		}
		return nil, fmt.Errorf("lock the daemon's socket: %w", err)
	}
	// Holding the lock, a socket file left here is stale.
	os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		lock.Close()
		return nil, fmt.Errorf("listen on %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		lock.Close()
		return nil, err
	}
	return &Listener{Listener: l, path: path, lock: lock}, nil
}

// Close stops listening, removes the socket, and releases the lock.
func (l *Listener) Close() error {
	err := l.Listener.Close()
	os.Remove(l.path)
	l.lock.Close()
	return err
}

// HeldLocks lists the daemon lock files in dir that a running daemon
// holds, such as those of a daemon from before Londok's rename (ADR-032).
func HeldLocks(dir string) ([]string, error) {
	locks, err := filepath.Glob(filepath.Join(dir, "*.sock.lock"))
	if err != nil {
		return nil, err
	}
	var held []string
	for _, path := range locks {
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			continue // gone meanwhile, or not ours
		}
		if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); errors.Is(err, unix.EWOULDBLOCK) {
			held = append(held, path)
		}
		f.Close() // releases the lock if it was taken
	}
	return held, nil
}
