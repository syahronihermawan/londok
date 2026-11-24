//go:build !unix

package terminal

import "os"

// notifyResize is a no-op where SIGWINCH does not exist.
func notifyResize() (<-chan os.Signal, func()) {
	return nil, func() {}
}
