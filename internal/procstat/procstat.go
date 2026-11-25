// Package procstat measures the CPU and memory use of process groups. It
// reads /proc on Linux; elsewhere it reports ErrUnsupported.
package procstat

import "errors"

// ErrUnsupported reports that this platform cannot be measured.
var ErrUnsupported = errors.New("resource usage is only measured on Linux")
