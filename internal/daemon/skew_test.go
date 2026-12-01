package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A daemon of another protocol is reported as such, with its version, and
// its PID is read from the socket without asking it.
func TestMismatchAndPeerPID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "d.sock")
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			bufio.NewReader(conn).ReadString('\n')
			json.NewEncoder(conn).Encode(welcome{Protocol: ProtocolVersion + 1, Version: "v-next", Error: &wireError{Message: "mismatch"}})
			conn.Close()
		}
	}()
	_, err = Dial(path, "v-now")
	var mismatch *MismatchError
	if !errors.As(err, &mismatch) || mismatch.DaemonVersion != "v-next" || mismatch.DaemonProtocol != ProtocolVersion+1 {
		t.Fatalf("Dial = %v", err)
	}
	if runtime.GOOS != "linux" {
		t.Skip("PeerPID is Linux only")
	}
	if pid, err := PeerPID(path); err != nil || pid != os.Getpid() {
		t.Errorf("PeerPID = %d, %v; want %d", pid, err, os.Getpid())
	}
	if _, err := PeerPID(filepath.Join(t.TempDir(), "none.sock")); !errors.Is(err, ErrNoDaemon) {
		t.Errorf("no daemon: %v", err)
	}
}
