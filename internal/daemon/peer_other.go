//go:build !linux

package daemon

import (
	"errors"
	"net"
)

// checkPeer relies on the socket directory's permissions where peer
// credentials are not read.
func checkPeer(net.Conn) error { return nil }

// PeerPID is not supported here: a daemon of another version is stopped by
// hand.
func PeerPID(string) (int, error) {
	return 0, errors.New("finding a daemon of another version is supported on Linux only; stop it with kill")
}
