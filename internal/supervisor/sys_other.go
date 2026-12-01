//go:build !unix

package supervisor

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/syahronihermawan/londok/internal/domain"
)

// Process groups are only implemented for Unix. Start fails on other
// platforms rather than running processes Londok cannot clean up.
const groupsSupported = false

func procAttr() *syscall.SysProcAttr { return nil }

func signalGroup(int, syscall.Signal) error { return errUnsupported }

func groupExists(int) bool { return false }

func exitSignal(any) string { return "" }

func startPTY(*exec.Cmd, domain.TerminalSize) (*os.File, error) { return nil, errUnsupported }

func setSize(*os.File, domain.TerminalSize) error { return errUnsupported }
