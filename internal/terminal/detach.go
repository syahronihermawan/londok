package terminal

import (
	"regexp"
	"slices"
)

// DetachKeyName is how the detach key is shown to users.
const DetachKeyName = "Ctrl-]"

// DetachByte is the detach key, Ctrl-], in the traditional encoding.
const DetachByte = 0x1d

// Ctrl-] in the kitty keyboard protocol ("CSI 93;5u", optionally with an
// event type: 1 press, 2 repeat, 3 release) and in xterm's modifyOtherKeys
// mode ("CSI 27;5;93~"). Programs such as coding agents may enable these.
var (
	kittyDetach  = regexp.MustCompile(`^93;5(?::([123]))?$`)
	xtermDetach  = "27;5;93"
	maxKeyEscape = 32
)

// InputEvent is either data to forward to the program or a detach-key press.
type InputEvent struct {
	Data   []byte
	Detach bool
}

// DetachScanner finds detach-key presses in terminal input. Input may split
// an escape sequence across reads; an incomplete CSI sequence is held until
// the next Scan or Flush. A lone ESC is never held, so programs that use the
// Escape key are not delayed.
type DetachScanner struct {
	pending []byte
}

// Scan returns the events in p, in order.
func (s *DetachScanner) Scan(p []byte) []InputEvent {
	if len(s.pending) > 0 {
		p = append(s.pending, p...)
		s.pending = nil
	}
	var events []InputEvent
	start := 0
	emitData := func(end int) {
		if end > start {
			events = append(events, InputEvent{Data: slices.Clone(p[start:end])})
		}
	}
	for i := 0; i < len(p); {
		switch {
		case p[i] == DetachByte:
			emitData(i)
			events = append(events, InputEvent{Detach: true})
			i++
			start = i
		case p[i] == esc && i+1 < len(p) && p[i+1] == '[':
			params, final, n, complete := parseCSI(p[i:])
			if !complete {
				if len(p)-i <= maxKeyEscape {
					emitData(i)
					s.pending = slices.Clone(p[i:])
					return events
				}
				i++
				continue
			}
			if detach, swallow := detachCSI(params, final); detach || swallow {
				emitData(i)
				if detach {
					events = append(events, InputEvent{Detach: true})
				}
				start = i + n
			}
			i += n
		default:
			i++
		}
	}
	emitData(len(p))
	return events
}

// detachCSI reports whether a CSI sequence is a detach-key press, or a
// detach-key release that should be swallowed.
func detachCSI(params string, final byte) (detach, swallow bool) {
	switch final {
	case 'u':
		m := kittyDetach.FindStringSubmatch(params)
		if m == nil {
			return false, false
		}
		if m[1] == "3" {
			return false, true
		}
		return true, false
	case '~':
		return params == xtermDetach, false
	}
	return false, false
}

// Flush returns any held partial sequence as data. Call it when no further
// input has arrived for a short while.
func (s *DetachScanner) Flush() []byte {
	p := s.pending
	s.pending = nil
	return p
}
