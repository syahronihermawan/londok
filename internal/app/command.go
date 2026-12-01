package app

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
)

// SplitCommand splits a command line into words the way a shell would quote
// them, without running a shell: '...' and "..." group words, and a
// backslash escapes the next character (inside "..." only before " \ $ `).
// Nothing else is interpreted, so |, &&, >, and $VAR are ordinary text; see
// ShellFeatures.
func SplitCommand(line string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord := false
	const (
		plain = iota
		single
		double
	)
	state := plain
	runes := []rune(line)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch state {
		case single:
			if r == '\'' {
				state = plain
			} else {
				cur.WriteRune(r)
			}
		case double:
			switch {
			case r == '"':
				state = plain
			case r == '\\' && i+1 < len(runes) && strings.ContainsRune("\"\\$`", runes[i+1]):
				i++
				cur.WriteRune(runes[i])
			default:
				cur.WriteRune(r)
			}
		default:
			switch {
			case r == ' ' || r == '\t':
				if inWord {
					words = append(words, cur.String())
					cur.Reset()
					inWord = false
				}
				continue
			case r == '\'':
				state = single
			case r == '"':
				state = double
			case r == '\\':
				if i+1 == len(runes) {
					return nil, errors.New("the command ends with a backslash")
				}
				i++
				cur.WriteRune(runes[i])
			case r == '\n' || r == '\r':
				return nil, errors.New("the command must be a single line")
			default:
				cur.WriteRune(r)
			}
			inWord = true
		}
	}
	if state != plain {
		return nil, errors.New("the command has an unclosed quote")
	}
	if inWord {
		words = append(words, cur.String())
	}
	if len(words) == 0 {
		return nil, errors.New("the command is empty")
	}
	return words, nil
}

// JoinCommand is the inverse of SplitCommand: it quotes words that need it.
func JoinCommand(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = quoteWord(w)
	}
	return strings.Join(quoted, " ")
}

func quoteWord(w string) string {
	if w != "" && !strings.ContainsAny(w, " \t'\"\\$`|&;<>()*?[]#~{}!") {
		return w
	}
	if !strings.Contains(w, "'") {
		return "'" + w + "'"
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`")
	return `"` + r.Replace(w) + `"`
}

// shellSyntax lists text that means something to a shell but is passed on
// literally by Londok.
var shellSyntax = []struct{ text, meaning string }{
	{"&&", "&& (run the next command)"},
	{"||", "|| (run on failure)"},
	{"|", "| (pipe)"},
	{";", "; (command separator)"},
	{">", "> (redirect)"},
	{"<", "< (redirect)"},
	{"$", "$ (variables)"},
	{"`", "` (command substitution)"},
	{"*", "* (wildcards)"},
	{"~", "~ (home directory)"},
}

// ShellFeatures names the shell syntax in a command's words, which Londok
// passes to the program literally. A command that needs it can run a shell
// explicitly: bash -c "...".
func ShellFeatures(words []string) []string {
	var found []string
	for _, s := range shellSyntax {
		for _, w := range words {
			if strings.Contains(w, s.text) && !(s.text == "|" && strings.Contains(w, "||")) {
				found = append(found, s.meaning)
				break
			}
		}
	}
	return found
}

// ShellHint explains what to do about shell features in a command line.
func ShellHint(line string) string {
	words, err := SplitCommand(line)
	if err != nil {
		return ""
	}
	features := ShellFeatures(words)
	if len(features) == 0 || isShell(words[0]) {
		return ""
	}
	return fmt.Sprintf("%s mean nothing without a shell and are passed to %s as text; to use them, run a shell: bash -c %s",
		strings.Join(features, ", "), words[0], quoteWord(strings.TrimSpace(line)))
}

func isShell(exe string) bool {
	switch exe[strings.LastIndexByte(exe, '/')+1:] {
	case "sh", "bash", "zsh", "fish", "dash", "ksh":
		return true
	}
	return false
}

// ParseReadyCheck reads "port 5432", "http <url>", or "log <text>", optionally
// followed by "timeout <duration>".
func ParseReadyCheck(text string) (domain.ReadyCheck, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return domain.ReadyCheck{}, nil
	}
	var c domain.ReadyCheck
	if i := strings.LastIndex(text, " timeout "); i >= 0 {
		d, err := time.ParseDuration(strings.TrimSpace(text[i+len(" timeout "):]))
		if err != nil || d <= 0 {
			return c, fmt.Errorf("ready check: %q is not a duration such as 30s", strings.TrimSpace(text[i+len(" timeout "):]))
		}
		c.Timeout, text = d, strings.TrimSpace(text[:i])
	}
	kind, value, _ := strings.Cut(text, " ")
	value = strings.TrimSpace(value)
	switch {
	case value == "":
		return c, errors.New("ready check: expected port <number>, http <url>, or log <text>")
	case kind == "port":
		port, err := strconv.Atoi(value)
		if err != nil || port < 1 || port > 65535 {
			return c, fmt.Errorf("ready check: %q is not a port", value)
		}
		c.Port = port
	case kind == "http":
		c.HTTP = value
	case kind == "log":
		c.Log = value
	default:
		return c, fmt.Errorf("ready check: unknown kind %q (expected port, http, or log)", kind)
	}
	return c, nil
}
