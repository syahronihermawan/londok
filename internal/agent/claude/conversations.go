package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// Claude Code keeps each conversation as a JSON-lines transcript in
// <config dir>/projects/<working directory>/<session ID>.jsonl, the
// directory named by replacing every character but letters and digits with
// "-". The transcript format is Claude Code's own and undocumented; only
// what names a conversation is read, and a transcript that cannot be read
// is listed by its ID. Verified with Claude Code VerifiedVersion (ADR-030).

// maxConversations bounds the list; older conversations are left out.
const maxConversations = 100

// transcriptPeek is how much of each end of a transcript is read: the
// title and first message are near the start, a later rename at the end.
const transcriptPeek = 64 << 10

var (
	notKeyChar = regexp.MustCompile(`[^A-Za-z0-9]`)
	uuidRE     = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// Conversations lists the conversations in the definition's working
// directory, in the configuration directory its env selects.
func (Provider) Conversations(ctx context.Context, def domain.AgentDefinition) ([]app.Conversation, error) {
	dir := filepath.Join(configDir(def), "projects", notKeyChar.ReplaceAllString(def.WorkingDir, "-"))
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []app.Conversation
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".jsonl")
		if !ok || !uuidRE.MatchString(id) || !e.Type().IsRegular() {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		title, empty := transcriptTitle(filepath.Join(dir, e.Name()), info.Size())
		if empty {
			continue // nothing was said: nothing to continue
		}
		out = append(out, app.Conversation{ID: id, Title: title, UpdatedAt: info.ModTime(), Size: info.Size()})
	}
	slices.SortFunc(out, func(a, b app.Conversation) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return out[:min(len(out), maxConversations)], nil
}

// configDir is Claude Code's configuration directory for a definition: its
// env's CLAUDE_CONFIG_DIR, Londok's own, or ~/.claude.
func configDir(def domain.AgentDefinition) string {
	if d := def.Env["CLAUDE_CONFIG_DIR"]; d != "" {
		return d
	}
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude")
}

// transcriptRecord holds the fields read from a transcript line.
type transcriptRecord struct {
	Type        string          `json:"type"`
	CustomTitle string          `json:"customTitle"`
	IsMeta      bool            `json:"isMeta"`
	IsSidechain bool            `json:"isSidechain"`
	Message     json.RawMessage `json:"message"`
}

// transcriptTitle names a conversation: its last custom title, else its
// first message. empty reports a transcript without a message, as long as
// all of it was read.
func transcriptTitle(path string, size int64) (title string, empty bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	head := make([]byte, min(size, transcriptPeek))
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	var tail []byte
	if size > transcriptPeek {
		tail = make([]byte, transcriptPeek)
		n, _ := f.ReadAt(tail, size-transcriptPeek)
		tail = tail[:n]
	}
	var first, named string
	said := false
	for _, chunk := range [][]byte{head, tail} {
		sc := bufio.NewScanner(bytes.NewReader(chunk))
		sc.Buffer(make([]byte, 0, 64<<10), transcriptPeek)
		for sc.Scan() {
			var r transcriptRecord
			if json.Unmarshal(sc.Bytes(), &r) != nil {
				continue // a line cut by the peek, or one of another shape
			}
			switch {
			case r.Type == "custom-title" && r.CustomTitle != "":
				named = r.CustomTitle
			case r.Type == "user" && !r.IsMeta && !r.IsSidechain:
				said = true
				if first == "" {
					first = messageText(r.Message)
				}
			case r.Type == "assistant":
				said = true
			}
		}
	}
	if named != "" {
		return oneLine(named), false
	}
	return oneLine(first), !said && size <= transcriptPeek
}

// messageText is a user message's text, or "" for one that is not typed
// text, such as a command's output or a tool result.
func messageText(raw json.RawMessage) string {
	var m struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	var text string
	if json.Unmarshal(m.Content, &text) != nil {
		var parts []struct{ Type, Text string }
		if json.Unmarshal(m.Content, &parts) != nil {
			return ""
		}
		for _, p := range parts {
			if p.Type == "text" {
				text = p.Text
				break
			}
		}
	}
	if strings.HasPrefix(strings.TrimSpace(text), "<") {
		return "" // a command, its output, or a caveat Claude Code added
	}
	return text
}

// oneLine is s on one line, at most 80 characters, without control
// characters.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, s)), " ")
	if utf8.RuneCountInString(s) > 80 {
		s = string([]rune(s)[:79]) + "…"
	}
	return s
}
