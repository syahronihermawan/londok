package supervisor

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
)

func TestLineWriter(t *testing.T) {
	var got []string
	w := newLineWriter(5, func(s string) { got = append(got, s) })
	for _, chunk := range []string{"ab", "c\nde", "f\r\n", "\n", "1234567890ab", "cd\nlast"} {
		w.Write([]byte(chunk))
	}
	w.Flush()
	want := []string{"abc", "def", "", "12345", "67890", "abcd", "last"}
	if !slices.Equal(got, want) {
		t.Errorf("lines = %q, want %q", got, want)
	}
}

func TestRing(t *testing.T) {
	r := newRing(3)
	if got := r.last(-1); len(got) != 0 {
		t.Errorf("empty ring = %v", got)
	}
	for i := range 5 {
		r.add(domain.LogLine{Text: string(rune('a' + i))})
	}
	texts := func(lines []domain.LogLine) string {
		var b strings.Builder
		for _, l := range lines {
			b.WriteString(l.Text)
		}
		return b.String()
	}
	if got := texts(r.last(-1)); got != "cde" {
		t.Errorf("last(-1) = %q, want cde", got)
	}
	if got := texts(r.last(2)); got != "de" {
		t.Errorf("last(2) = %q, want de", got)
	}
	if got := texts(r.last(10)); got != "cde" {
		t.Errorf("last(10) = %q, want cde", got)
	}
}

func TestBrokerLagged(t *testing.T) {
	b := newBroker()
	sub := b.subscribe(2)
	for range 5 {
		b.publish(domain.ProcessEvent{Type: domain.EventOutput})
	}
	// Two delivered, three dropped.
	<-sub.Events()
	<-sub.Events()
	b.publish(domain.ProcessEvent{Type: domain.EventOutput})
	if ev := <-sub.Events(); ev.Type != domain.EventLagged || ev.Dropped != 3 {
		t.Fatalf("event = %+v, want lagged with 3 dropped", ev)
	}
	if ev := <-sub.Events(); ev.Type != domain.EventOutput || ev.Seq != 6 {
		t.Fatalf("event = %+v, want output seq 6", ev)
	}

	sub.Close()
	sub.Close() // idempotent
	if _, ok := <-sub.Events(); ok {
		t.Error("channel open after Close")
	}
	b.close()
	b.publish(domain.ProcessEvent{}) // no panic after close
	if _, ok := <-b.subscribe(1).Events(); ok {
		t.Error("subscription after close is open")
	}
}

func TestOpenLogPrunesOldFiles(t *testing.T) {
	dir := t.TempDir()
	old := []string{"20200101T000000.000000000Z-run1.log", "20200102T000000.000000000Z-run1.log", "20200103T000000.000000000Z-run7.log"}
	for _, name := range append(slices.Clone(old), "notes.txt", "other.log") {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sink, path, err := openLog(dir, 2, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 2, 1000)
	if err != nil {
		t.Fatal(err)
	}
	sink.write(domain.LogLine{Time: time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC), Stream: domain.StreamStderr, Text: "boom"})
	if err := sink.close(); err != nil {
		t.Fatal(err)
	}

	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := []string{"20200103T000000.000000000Z-run7.log", "20260101T000000.000000000Z-run2.log", "notes.txt", "other.log"}
	if !slices.Equal(names, want) {
		t.Errorf("files = %v, want %v", names, want)
	}
	data, _ := os.ReadFile(path)
	if got := string(data); got != "2026-01-01T00:00:01Z stderr boom\n" {
		t.Errorf("log content = %q", got)
	}
}

func TestMergeEnv(t *testing.T) {
	got := mergeEnv([]string{"A=1", "B=2", "PATH=/bin"}, map[string]string{"B": "x", "C": "y"})
	want := []string{"A=1", "PATH=/bin", "B=x", "C=y"}
	if !slices.Equal(got, want) {
		t.Errorf("mergeEnv = %v, want %v", got, want)
	}
}
