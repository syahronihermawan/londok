//go:build unix

package supervisor

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/syahronihermawan/londok/internal/domain"
)

const groupsSupported = true

// procAttr puts the child in a new process group whose ID equals its PID, so
// the whole tree it spawns can be signalled together, and so terminal
// signals such as Ctrl-C reach Londok rather than the child directly.
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// signalGroup sends sig to every process in group pgid. A group that no
// longer exists is not an error.
func signalGroup(pgid int, sig syscall.Signal) error {
	if pgid <= 0 {
		return errors.New("invalid process group")
	}
	if err := syscall.Kill(-pgid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// groupExists reports whether any process remains in group pgid.
func groupExists(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// exitSignal returns the name of the signal that terminated a process, if any.
func exitSignal(sys any) string {
	if ws, ok := sys.(syscall.WaitStatus); ok && ws.Signaled() {
		return ws.Signal().String()
	}
	return ""
}

// startPTY starts cmd as the leader of a new session whose controlling
// terminal is a new PTY, so its process group ID equals its PID as for
// managed processes. It returns the PTY master.
//
// The master is converted to a non-blocking descriptor managed by Go's
// poller: with the blocking descriptor creack/pty returns, Close does not
// interrupt a pending Read, and the reader goroutine could never be stopped.
func startPTY(cmd *exec.Cmd, size domain.TerminalSize) (*os.File, error) {
	ws := &pty.Winsize{Cols: uint16(size.Cols), Rows: uint16(size.Rows)}
	master, err := pty.StartWithAttrs(cmd, ws, &syscall.SysProcAttr{Setsid: true, Setctty: true})
	if err != nil {
		return nil, err
	}
	fd, err := syscall.Dup(int(master.Fd()))
	master.Close()
	if err != nil {
		return nil, killStarted(cmd, err)
	}
	if err := syscall.SetNonblock(fd, true); err != nil {
		syscall.Close(fd)
		return nil, killStarted(cmd, err)
	}
	return os.NewFile(uintptr(fd), "/dev/ptmx"), nil
}

// killStarted kills and reaps a process whose setup failed after it started.
func killStarted(cmd *exec.Cmd, err error) error {
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	return err
}

// setSize sets the PTY window size; the kernel then sends SIGWINCH to the
// terminal's foreground process group.
//
// It does not use pty.Setsize, which calls master.Fd(): Fd races with a
// concurrent Close (found by the race detector) and switches the descriptor
// back to blocking mode. Control keeps the descriptor alive during the ioctl,
// so closing the master concurrently is safe.
func setSize(master *os.File, size domain.TerminalSize) error {
	conn, err := master.SyscallConn()
	if err != nil {
		return err
	}
	ws := &unix.Winsize{Col: uint16(size.Cols), Row: uint16(size.Rows)}
	var ioctlErr error
	if err := conn.Control(func(fd uintptr) {
		ioctlErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, ws)
	}); err != nil {
		return err
	}
	return ioctlErr
}
