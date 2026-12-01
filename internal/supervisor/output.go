package supervisor

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
)

// lineWriter splits a byte stream into lines and passes each to emit. Lines
// longer than max bytes are split into chunks so output without newlines
// (progress bars) cannot grow memory without bound. A lineWriter is used by
// one goroutine at a time: os/exec copies each stream on its own goroutine,
// and Flush runs only after Wait has returned.
type lineWriter struct {
	buf  []byte
	max  int
	emit func(text string)
}

func newLineWriter(max int, emit func(string)) *lineWriter {
	return &lineWriter{max: max, emit: emit}
}

func (w *lineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			w.buf = append(w.buf, p...)
			break
		}
		w.buf = append(w.buf, p[:i]...)
		p = p[i+1:]
		w.emitLine()
	}
	for len(w.buf) >= w.max {
		w.emit(string(w.buf[:w.max]))
		w.buf = append(w.buf[:0], w.buf[w.max:]...)
	}
	return n, nil
}

func (w *lineWriter) emitLine() {
	line := w.buf
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	for len(line) > w.max {
		w.emit(string(line[:w.max]))
		line = line[w.max:]
	}
	w.emit(string(line))
	w.buf = w.buf[:0]
}

// Flush emits any buffered partial line.
func (w *lineWriter) Flush() {
	if len(w.buf) > 0 {
		w.emitLine()
	}
}

// ring keeps the most recent lines of a run in memory.
type ring struct {
	mu    sync.Mutex
	lines []domain.LogLine
	next  int
	full  bool
}

func newRing(size int) *ring {
	return &ring{lines: make([]domain.LogLine, size)}
}

func (r *ring) add(l domain.LogLine) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines[r.next] = l
	r.next = (r.next + 1) % len(r.lines)
	if r.next == 0 {
		r.full = true
	}
}

// last returns up to n of the most recent lines, oldest first.
func (r *ring) last(n int) []domain.LogLine {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ordered []domain.LogLine
	if r.full {
		ordered = append(slices.Clone(r.lines[r.next:]), r.lines[:r.next]...)
	} else {
		ordered = slices.Clone(r.lines[:r.next])
	}
	if n >= 0 && n < len(ordered) {
		ordered = ordered[len(ordered)-n:]
	}
	return ordered
}

// logSink writes a run's output to a file, up to max bytes. A write error
// disables the file but never affects the process. A nil *logSink discards.
type logSink struct {
	mu        sync.Mutex
	f         *os.File
	written   int64
	max       int64
	truncated bool
	err       error
}

func (l *logSink) write(line domain.LogLine) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil || l.truncated || l.err != nil {
		return
	}
	entry := fmt.Sprintf("%s %s %s\n", line.Time.UTC().Format(time.RFC3339Nano), line.Stream, line.Text)
	if l.written+int64(len(entry)) > l.max {
		l.truncated = true
		entry = fmt.Sprintf("[log truncated: reached %d bytes; later output is kept in memory only]\n", l.max)
	}
	n, err := l.f.WriteString(entry)
	l.written += int64(n)
	if err != nil {
		l.err = err
	}
}

// close closes the file and reports the first error seen.
func (l *logSink) close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return l.err
	}
	if err := l.f.Close(); err != nil && l.err == nil {
		l.err = err
	}
	l.f = nil
	return l.err
}

const logExt = ".log"

// openLog creates the log file for a run in dir, first deleting the oldest
// log files so that at most keep remain including the new one. File names
// start with a UTC timestamp so they sort chronologically across Londok
// restarts; only files with that shape are ever deleted.
func openLog(dir string, run int, now time.Time, keep int, max int64) (*logSink, string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", fmt.Errorf("create log directory: %w", err)
	}
	if err := pruneLogs(dir, keep-1); err != nil {
		return nil, "", err
	}
	name := fmt.Sprintf("%s-run%d%s", now.UTC().Format("20060102T150405.000000000Z"), run, logExt)
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, "", fmt.Errorf("create log file: %w", err)
	}
	return &logSink{f: f, max: max}, path, nil
}

func pruneLogs(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read log directory: %w", err)
	}
	var logs []string
	for _, e := range entries {
		if e.Type().IsRegular() && isLogName(e.Name()) {
			logs = append(logs, e.Name())
		}
	}
	slices.Sort(logs)
	for len(logs) > max(keep, 0) {
		if err := os.Remove(filepath.Join(dir, logs[0])); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove old log: %w", err)
		}
		logs = logs[1:]
	}
	return nil
}

// isLogName matches names created by openLog: "<timestamp>Z-run<N>.log".
func isLogName(name string) bool {
	base, ok := strings.CutSuffix(name, logExt)
	if !ok {
		return false
	}
	ts, run, ok := strings.Cut(base, "Z-run")
	return ok && len(ts) > 0 && ts[0] >= '0' && ts[0] <= '9' && run != ""
}
