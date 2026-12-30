// Package emergency stops everything that AI does through Jentera, at once and until a
// person allows it again. Stopped survives a restart.
package emergency

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/permission"
)

// Record is who last stopped or resumed AI.
type Record struct {
	Stopped bool
	ByID    *uuid.UUID
	ByName  *string
	At      *time.Time
	Note    string
}

// Repository is the storage this package needs.
type Repository interface {
	Load(ctx context.Context) (Record, error)
	Save(ctx context.Context, state Record) error
}

// What is known about an AI session that was running at the stop.
const (
	Ended       = "ended"       // proven
	Interrupted = "interrupted" // Ctrl+C was sent
	Unreachable = "unreachable" // the server is disconnected; Ctrl+C is still to be sent
)

// Item is an AI session that was running at the stop.
type Item struct {
	Session core.Ref `json:"session"`
	Server  core.Ref `json:"server"`
	State   string   `json:"state"`
}

// Halter stops one kind of AI work. Check already fails when Halt is called, so nothing
// new starts meanwhile.
type Halter interface {
	Halt(ctx context.Context) error
	// Halted returns the sessions that the last Halt stopped, as they are now.
	Halted(ctx context.Context) []Item
}

// Service holds the switch.
type Service struct {
	repo    Repository
	audit   *audit.Service
	events  *core.Events
	halters []Halter

	changing sync.Mutex // one stop or resume at a time
	mu       sync.Mutex
	state    Record
}

func New(repo Repository, audit *audit.Service, events *core.Events) *Service {
	return &Service{repo: repo, audit: audit, events: events}
}

// OnStop registers h. Call it before serving requests.
func (s *Service) OnStop(h Halter) { s.halters = append(s.halters, h) }

// Start reads the switch as the previous run left it. Call it before anything that asks
// Check.
func (s *Service) Start(ctx context.Context) error {
	state, err := s.repo.Load(ctx)
	if err == nil {
		s.set(state)
	}
	return err
}

func (s *Service) set(state Record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = state
}

func (s *Service) current() Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// Check returns an error while AI is stopped.
func (s *Service) Check() error {
	if s.current().Stopped {
		return core.Conflict("ai_stopped", "Semua AI sedang dihentikan lewat stop darurat")
	}
	return nil
}

// State is the switch as the API shows it.
type State struct {
	Stopped  bool       `json:"stopped"`
	By       *core.Ref  `json:"by"`
	At       *time.Time `json:"at"`
	Note     string     `json:"note"`
	Sessions []Item     `json:"sessions"`
}

func (s *Service) State(ctx context.Context) State {
	r := s.current()
	state := State{Stopped: r.Stopped, By: core.RefOf(r.ByID, r.ByName), At: r.At, Note: r.Note, Sessions: []Item{}}
	if r.Stopped {
		for _, h := range s.halters {
			state.Sessions = append(state.Sessions, h.Halted(ctx)...)
		}
	}
	return state
}

// Changed sends the state to the browsers. Halters call it when a halted session changed.
func (s *Service) Changed(ctx context.Context) {
	s.events.Publish(core.Event{Type: "emergency.updated", Data: s.State(ctx), Permission: permission.SessionRead})
}

// Stop stops all AI in the name of the person in ctx. Stopping again halts again.
func (s *Service) Stop(ctx context.Context, note string) (State, error) {
	s.changing.Lock()
	defer s.changing.Unlock()
	// The person may close the page: the rest must still happen.
	ctx = context.WithoutCancel(ctx)
	state := by(ctx, true, note)
	s.set(state) // before anything that can fail
	err := s.repo.Save(ctx, state)
	s.audit.Record(ctx, audit.Entry{Action: "emergency.stop", Details: details(note)})
	var halting sync.WaitGroup
	for _, h := range s.halters {
		halting.Go(func() {
			if err := h.Halt(ctx); err != nil {
				slog.Error("Stopping AI work failed", "error", err)
			}
		})
	}
	halting.Wait()
	s.Changed(ctx)
	return s.State(ctx), err
}

// Resume allows AI again. What was stopped stays stopped.
func (s *Service) Resume(ctx context.Context, note string) (State, error) {
	s.changing.Lock()
	defer s.changing.Unlock()
	if !s.current().Stopped {
		return State{}, core.Conflict("not_stopped", "AI sedang tidak dihentikan")
	}
	state := by(ctx, false, note)
	if err := s.repo.Save(ctx, state); err != nil {
		return State{}, errors.Join(errors.New("AI stays stopped"), err)
	}
	s.set(state)
	s.audit.Record(ctx, audit.Entry{Action: "emergency.resume", Details: details(note)})
	s.Changed(ctx)
	return s.State(ctx), nil
}

func by(ctx context.Context, stopped bool, note string) Record {
	actor, now := core.Actor(ctx), time.Now()
	return Record{Stopped: stopped, ByID: &actor.ID, ByName: &actor.Name, At: &now, Note: note}
}

func details(note string) map[string]any {
	if note == "" {
		return nil
	}
	return map[string]any{"note": note}
}
