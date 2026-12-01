package daemon

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// checkPeer refuses a client running as another user. The socket's
// directory already keeps others out; this is a second check.
func checkPeer(conn net.Conn) error {
	cred, err := peerCred(conn)
	if err != nil || cred == nil {
		return err
	}
	if int(cred.Uid) != os.Getuid() {
		return fmt.Errorf("client runs as user %d", cred.Uid)
	}
	return nil
}

// PeerPID returns the PID of the daemon listening at path, read from the
// socket rather than asked, so it works with a daemon of any version: one
// that speaks another protocol is stopped by signalling it.
func PeerPID(path string) (int, error) {
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return 0, ErrNoDaemon
		}
		return 0, fmt.Errorf("connect to the DevDock daemon: %w", err)
	}
	defer conn.Close()
	cred, err := peerCred(conn)
	switch {
	case err != nil:
		return 0, err
	case cred == nil || cred.Pid <= 0:
		return 0, errors.New("the DevDock daemon's PID is unknown")
	case int(cred.Uid) != os.Getuid():
		return 0, fmt.Errorf("the DevDock daemon runs as user %d", cred.Uid)
	}
	return int(cred.Pid), nil
}

// peerCred reads the credentials of a Unix socket's other end; nil for
// other connections.
func peerCred(conn net.Conn) (*unix.Ucred, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return nil, nil
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return nil, err
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	return cred, credErr
}
