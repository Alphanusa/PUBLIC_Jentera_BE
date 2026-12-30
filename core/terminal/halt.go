package terminal

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core/emergency"
)

// OnHalted registers f for changes of sessions that Halt stopped.
func (s *Service) OnHalted(f func(ctx context.Context)) { s.halting = f }

// Halt sends Ctrl+C to every running session of an AI, whoever holds control. One whose
// server is disconnected gets it as soon as it is attached again.
func (s *Service) Halt(ctx context.Context) error {
	s.mu.Lock()
	for _, t := range s.terminals {
		t.mu.Lock()
		t.halted = ""
		if t.row.Status != StatusEnded && (t.row.ConnectionID != nil || t.row.ChatID != nil) {
			t.halted = emergency.Unreachable
		}
		t.mu.Unlock()
	}
	s.mu.Unlock()
	for _, t := range s.halted() {
		t.halt(ctx)
	}
	return nil
}

// halt interrupts a session that Halt could not reach yet.
func (t *Terminal) halt(ctx context.Context) {
	t.mu.Lock()
	waiting := t.halted == emergency.Unreachable
	t.mu.Unlock()
	if !waiting {
		return
	}
	if _, err := t.svc.Interrupt(ctx, t.row.ID); err != nil {
		return // attaching tries again
	}
	t.mu.Lock()
	t.halted = emergency.Interrupted
	t.mu.Unlock()
}

func (s *Service) halted() []*Terminal {
	s.mu.Lock()
	defer s.mu.Unlock()
	var list []*Terminal
	for _, t := range s.terminals {
		t.mu.Lock()
		if t.halted != "" {
			list = append(list, t)
		}
		t.mu.Unlock()
	}
	return list
}

// Halted implements emergency.Halter.
func (s *Service) Halted(context.Context) []emergency.Item {
	items := []emergency.Item{}
	for _, t := range s.halted() {
		t.mu.Lock()
		item := emergency.Item{Session: t.ref(), Server: t.server(), State: t.halted}
		if t.row.Status == StatusEnded {
			item.State = emergency.Ended
		}
		t.mu.Unlock()
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b emergency.Item) int { return strings.Compare(a.Session.Name, b.Session.Name) })
	return items
}

// HeldBy reports whether a user or a chat holds control.
func (t *Terminal) HeldBy(id uuid.UUID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.row.ControlID != nil && *t.row.ControlID == id
}

var _ emergency.Halter = (*Service)(nil)
