//go:build !linux

package daemon

import "errors"

// processStart is not available: without it, no run is ever found left
// behind, so none is reported or stopped.
func processStart(int) (uint64, error) {
	return 0, errors.New("process start times are read on Linux only")
}
