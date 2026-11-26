//go:build !linux

package daemon

import "net"

// checkPeer relies on the socket directory's permissions where peer
// credentials are not read.
func checkPeer(net.Conn) error { return nil }
