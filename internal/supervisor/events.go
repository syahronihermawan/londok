package supervisor

import (
	"sync"

	"github.com/syahronihermawan/londok/internal/domain"
)

// broker fans events out to subscribers without ever blocking the publisher.
// A subscriber whose queue is full loses events and is told how many with an
// EventLagged once it has room again.
type broker struct {
	mu     sync.Mutex
	seq    uint64
	subs   map[*subscription]struct{}
	closed bool
}

func newBroker() *broker {
	return &broker{subs: map[*subscription]struct{}{}}
}

type subscription struct {
	b       *broker
	ch      chan domain.ProcessEvent
	dropped int // guarded by b.mu
}

func (s *subscription) Events() <-chan domain.ProcessEvent { return s.ch }

// Close stops delivery and closes the events channel. It is idempotent.
func (s *subscription) Close() {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	if _, ok := s.b.subs[s]; ok {
		delete(s.b.subs, s)
		close(s.ch)
	}
}

func (b *broker) subscribe(buffer int) *subscription {
	sub := &subscription{b: b, ch: make(chan domain.ProcessEvent, max(buffer, 1))}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		close(sub.ch)
		return sub
	}
	b.subs[sub] = struct{}{}
	return sub
}

func (b *broker) publish(ev domain.ProcessEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.seq++
	ev.Seq = b.seq
	for sub := range b.subs {
		if sub.dropped > 0 {
			select {
			case sub.ch <- domain.ProcessEvent{Type: domain.EventLagged, Dropped: sub.dropped}:
				sub.dropped = 0
			default:
				sub.dropped++
				continue
			}
		}
		select {
		case sub.ch <- ev:
		default:
			sub.dropped++
		}
	}
}

// close ends every subscription. Later subscriptions are closed immediately.
func (b *broker) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for sub := range b.subs {
		delete(b.subs, sub)
		close(sub.ch)
	}
}
