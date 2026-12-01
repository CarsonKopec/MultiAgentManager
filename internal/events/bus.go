// Package events fans out committed run events to live subscribers.
package events

import (
	"sync"

	"crew/internal/model"
)

// Bus delivers events to subscribers. Slow subscribers are disconnected
// rather than blocking the coordinator; they reconnect with their cursor.
type Bus struct {
	mu   sync.Mutex
	subs map[int]*Sub
	next int
}

// Sub is one subscription.
type Sub struct {
	C      chan *model.Event
	id     int
	closed bool
	bus    *Bus
}

func New() *Bus { return &Bus{subs: map[int]*Sub{}} }

// Subscribe registers a subscriber with a bounded buffer.
func (b *Bus) Subscribe(buffer int) *Sub {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next++
	s := &Sub{C: make(chan *model.Event, buffer), id: b.next, bus: b}
	b.subs[s.id] = s
	return s
}

// Close removes the subscription.
func (s *Sub) Close() {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	if !s.closed {
		s.closed = true
		delete(s.bus.subs, s.id)
		close(s.C)
	}
}

// Publish sends an event to every subscriber without blocking.
func (b *Bus) Publish(e *model.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, s := range b.subs {
		select {
		case s.C <- e:
		default:
			s.closed = true
			delete(b.subs, id)
			close(s.C)
		}
	}
}
