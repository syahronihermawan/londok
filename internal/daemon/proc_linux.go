package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
)

// processStart returns a process's start time, in clock ticks since boot,
// from field 22 of /proc/<pid>/stat. The command name (field 2) is in
// parentheses and may contain spaces, so fields are counted after its end.
// A process that ended but was not reaped yet (a zombie) has none.
func processStart(pid int) (uint64, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return 0, errors.New("unexpected /proc stat format")
	}
	fields := bytes.Fields(data[end+1:])
	// fields[0] is field 3 (state), so field 22 is fields[19].
	if len(fields) < 20 {
		return 0, errors.New("unexpected /proc stat format")
	}
	if string(fields[0]) == "Z" {
		return 0, errors.New("process has ended") // a zombie, not reaped yet
	}
	return strconv.ParseUint(string(fields[19]), 10, 64)
}
