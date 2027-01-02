package core

import (
	"sync"

	"github.com/google/uuid"
)

// Event is one change for the browsers that listen on /v1/events. Permission is
// what a user needs to receive it. With a UserID only that user does.
type Event struct {
	Type       string    `json:"type"`
	Data       any       `json:"data,omitempty"`
	Permission string    `json:"-"`
	UserID     uuid.UUID `json:"-"`
}

// Events hands every published event to every subscriber.
type Events struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

func NewEvents() *Events { return &Events{subs: map[chan Event]struct{}{}} }

// Publish never waits: a subscriber that is 256 events behind has its channel
// closed, and its browser connects again and fetches the lists.
func (e *Events) Publish(event Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for ch := range e.subs {
		select {
		case ch <- event:
		default:
			delete(e.subs, ch)
			close(ch)
		}
	}
}

// Subscribe returns a channel of events and a function that ends the subscription.
func (e *Events) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 256)
	e.mu.Lock()
	e.subs[ch] = struct{}{}
	e.mu.Unlock()
	return ch, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if _, ok := e.subs[ch]; ok {
			delete(e.subs, ch)
			close(ch)
		}
	}
}
