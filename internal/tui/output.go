package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/domain"
)

// logLine is a line of process output as the output pane shows it.
type logLine struct {
	text   string // with colors (SGR sequences) kept
	plain  string // without any escape sequences, for searching
	stderr bool
}

func newLogLine(l domain.LogLine) logLine {
	text := sanitize(l.Text)
	return logLine{text: text, plain: ansi.Strip(text), stderr: l.Stream == domain.StreamStderr}
}

// sanitize keeps a line's colors but removes everything else that could
// disturb the layout: cursor movement, screen clearing, titles (OSC), and
// control characters. As in a terminal, text before a carriage return is
// overwritten by what follows it, which is how progress bars redraw.
func sanitize(s string) string {
	if strings.Contains(s, "\r") {
		parts := strings.Split(s, "\r")
		for i := len(parts) - 1; i >= 0; i-- {
			if strings.TrimSpace(ansi.Strip(stripControls(parts[i]))) != "" {
				s = parts[i]
				break
			}
		}
	}
	var b strings.Builder
	colored := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == 0x1b:
			n, keep := escapeLen(s[i:])
			if keep {
				b.WriteString(s[i : i+n])
				colored = true
			}
			i += n - 1
		case c == '\t':
			b.WriteString("    ")
		case c < 0x20 || c == 0x7f:
		default:
			b.WriteByte(c)
		}
	}
	if colored {
		b.WriteString("\x1b[0m") // colors never leak past the line
	}
	return b.String()
}

// escapeLen returns the length of the escape sequence at the start of s,
// and whether it sets colors or text attributes (CSI ... m).
func escapeLen(s string) (int, bool) {
	if len(s) < 2 {
		return len(s), false
	}
	switch s[1] {
	case '[': // CSI: parameters, then a final byte in 0x40-0x7e
		for j := 2; j < len(s); j++ {
			if s[j] >= 0x40 && s[j] <= 0x7e {
				return j + 1, s[j] == 'm'
			}
		}
		return len(s), false
	case ']', 'P', '_', '^': // OSC, DCS, APC, PM: until BEL or ST
		for j := 2; j < len(s); j++ {
			if s[j] == 0x07 {
				return j + 1, false
			}
			if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2, false
			}
		}
		return len(s), false
	}
	return 2, false
}

// cleanLine removes all escape sequences and control characters.
func cleanLine(s string) string { return ansi.Strip(sanitize(s)) }

// outputView is how the output pane shows a list of lines.
type outputView struct {
	filter string // show only lines containing it, ignoring case
	wrap   bool
}

// lines renders logs to at most width cells per line: filtered, wrapped,
// with stderr lines marked.
func (v outputView) lines(logs []logLine, width int) []string {
	var out []string
	needle := strings.ToLower(v.filter)
	gutter := lipgloss.NewStyle().Foreground(colorRed).Render("▌")
	for _, l := range logs {
		text := l.text
		if needle != "" {
			if !strings.Contains(strings.ToLower(l.plain), needle) {
				continue
			}
			text = highlightMatches(l.plain, v.filter)
		}
		prefix, w := " ", width-1
		if l.stderr {
			prefix = gutter
		}
		if !v.wrap {
			out = append(out, prefix+ansi.Truncate(text, w, "…"))
			continue
		}
		for _, part := range strings.Split(ansi.Wrap(text, max(w, 1), ""), "\n") {
			out = append(out, prefix+part)
		}
	}
	return out
}

// highlightMatches marks each case-insensitive occurrence of needle.
func highlightMatches(text, needle string) string {
	if needle == "" {
		return text
	}
	mark := lipgloss.NewStyle().Background(colorYellow).Foreground(colorBase)
	lower, n := strings.ToLower(text), strings.ToLower(needle)
	var b strings.Builder
	for {
		i := strings.Index(lower, n)
		if i < 0 {
			b.WriteString(text)
			return b.String()
		}
		b.WriteString(text[:i])
		b.WriteString(mark.Render(text[i : i+len(n)]))
		text, lower = text[i+len(n):], lower[i+len(n):]
	}
}

// stripControls removes control characters, keeping escape sequences.
func stripControls(s string) string {
	return strings.Map(func(r rune) rune {
		if r != 0x1b && (r < 0x20 || r == 0x7f) {
			return -1
		}
		return r
	}, s)
}
