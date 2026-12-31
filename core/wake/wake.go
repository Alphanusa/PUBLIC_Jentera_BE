// Package wake tells a chat that work it started is ready for it: an agent is done or asks
// something, a task has to be looked at, or a list of tasks is over. A chat cannot be
// called, so a notice waits here until the chat asks for it (Take), and is sent to the
// address where its app wants to hear of it, if the app gave one (Subscribe).
package wake

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
)

// What a notice is about.
const (
	TaskList = "task_list"
	Task     = "task"
	Agent    = "agent" // the object is its terminal session
)

const (
	// keep is how long a notice stays that nobody asked for.
	keep = 30 * 24 * time.Hour
	// grace is how long a chat that waits right now has to take a notice before it is sent.
	grace = 3 * time.Second
	// lookEvery is how often the deliveries are looked at without a reason.
	lookEvery = time.Minute
)

// Notice is one thing that a chat has to look at.
type Notice struct {
	ID           uuid.UUID
	ConnectionID uuid.UUID
	ChatID       uuid.UUID
	About        string
	ObjectID     uuid.UUID
	ListID       *uuid.UUID // of a task
	Title        string
	Status       string    // of the object, when the notice was made
	SeenBy       *string   // the wait that told the chat
	CreatedAt    time.Time // when the object got its status
}

// Subscription is where an app hears of the notices of one chat.
type Subscription struct {
	ID             string
	ConnectionID   uuid.UUID
	ChatID         uuid.UUID
	URL            string
	Secret         []byte // encrypted, like OldSecret
	OldSecret      []byte
	OldSecretUntil *time.Time
	ExpiresAt      *time.Time // nil: when the app or a person ends it
	LastError      *string
	DeliveredAt    *time.Time
	CreatedAt      time.Time
}

func (s *Subscription) expired(now time.Time) bool {
	return s.ExpiresAt != nil && !now.Before(*s.ExpiresAt)
}

// Delivery is a notice that still has to be sent to a subscription.
type Delivery struct {
	ID             uuid.UUID
	NoticeID       uuid.UUID
	SubscriptionID string
	Attempts       int
	NextAt         time.Time
}

// Repository keeps all of these.
type Repository interface {
	// Add stores a notice in place of the unseen ones about the same object, and a delivery
	// at next for every subscription of its chat. It returns core.ErrDuplicate when there is
	// one already for the same status at the same time.
	Add(ctx context.Context, n *Notice, next time.Time) error
	Notice(ctx context.Context, id uuid.UUID) (*Notice, error)
	// Notices returns those of a chat that nobody has seen or that the wait has, the oldest
	// first.
	Notices(ctx context.Context, chatID uuid.UUID, wait string) ([]Notice, error)
	// See marks notices that nobody has seen, and drops their deliveries.
	See(ctx context.Context, ids []uuid.UUID, wait string) error

	Subscription(ctx context.Context, id string) (*Subscription, error)
	// SaveSubscription stores a new one, or everything of one that is there.
	SaveSubscription(ctx context.Context, s *Subscription) error
	// Sent stores how the last delivery went.
	Sent(ctx context.Context, id string, problem *string, deliveredAt *time.Time) error
	// DeleteSubscription returns core.ErrNotFound when there is none.
	DeleteSubscription(ctx context.Context, id string) error
	DeleteOfConnection(ctx context.Context, connectionID uuid.UUID) error

	// Deliveries returns the next ones, the first due first.
	Deliveries(ctx context.Context, limit int) ([]Delivery, error)
	SaveDelivery(ctx context.Context, d *Delivery) error
	DeleteDelivery(ctx context.Context, id uuid.UUID) error

	// Clean deletes notices from before, and subscriptions that expired before now.
	Clean(ctx context.Context, before, now time.Time) error
}

// Deps are the parts of Jentera that this needs.
type Deps struct {
	Repo  Repository
	Vault *core.Vault
	// Allowed returns an error for a connection that may not do anything now.
	Allowed func(ctx context.Context, connectionID uuid.UUID) error
	// Stopped reports whether a person stopped all AI, which nothing should wake then.
	Stopped func() bool
	// Local is only for development: an app may be on this network and without TLS.
	Local bool
}

// Service keeps the notices.
type Service struct {
	Deps
	client *http.Client
	kick   chan struct{}

	mu      sync.Mutex
	changed chan struct{} // closed at every notice
}

func New(deps Deps) *Service {
	return &Service{Deps: deps, client: core.PublicClient(sendTimeout, deps.Local), kick: make(chan struct{}, 1), changed: make(chan struct{})}
}

// Add tells the chat of a notice. What fails is logged: the work itself went well.
func (s *Service) Add(ctx context.Context, n Notice) {
	ctx = context.WithoutCancel(ctx)
	n.ID, n.CreatedAt = core.NewID(), n.CreatedAt.Truncate(time.Microsecond) // as databases do
	err := s.Repo.Add(ctx, &n, time.Now().Add(grace))
	if errors.Is(err, core.ErrDuplicate) {
		return
	}
	if err != nil {
		slog.Error("Storing a notice for a chat failed", "chat_id", n.ChatID, "error", err)
		return
	}
	s.mu.Lock()
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Changed returns a channel that is closed at the next notice.
func (s *Service) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// Take returns what the chat has to look at, and marks it as seen by the wait, a name that
// the caller made up. The same wait gets the same answer again. Notices that current says
// no to are over already.
func (s *Service) Take(ctx context.Context, chatID uuid.UUID, wait string, current func(*Notice) (bool, error)) ([]Notice, error) {
	mine := func(n Notice) bool { return n.SeenBy == nil }
	all, err := s.Repo.Notices(ctx, chatID, wait)
	if err != nil {
		return nil, err
	}
	if seen := slices.DeleteFunc(slices.Clone(all), mine); len(seen) > 0 {
		return seen, nil
	}
	var ids []uuid.UUID
	for i := range all {
		ok, err := current(&all[i])
		if err != nil {
			return nil, err
		}
		if ok {
			ids = append(ids, all[i].ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if err := s.Repo.See(ctx, ids, wait); err != nil {
		return nil, err
	}
	// Another wait may have been faster.
	all, err = s.Repo.Notices(ctx, chatID, wait)
	return slices.DeleteFunc(all, mine), err
}

// ConnectionEnded forgets where the app of a connection wanted to hear of its chats.
func (s *Service) ConnectionEnded(ctx context.Context, id uuid.UUID) {
	if err := s.Repo.DeleteOfConnection(ctx, id); err != nil {
		slog.Error("Deleting the subscriptions of a connection failed", "connection_id", id, "error", err)
	}
}

// Start sends the notices until ctx ends.
func (s *Service) Start(ctx context.Context) {
	core.Background.Go("Telling chats about their work failed", func() {
		timer, cleaned := time.NewTimer(0), time.Time{}
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.kick:
			case <-timer.C:
			}
			if now := time.Now(); now.Sub(cleaned) > time.Hour {
				if err := s.Repo.Clean(ctx, now.Add(-keep), now); err != nil {
					slog.Error("Cleaning up the notices for chats failed", "error", err)
				}
				cleaned = now
			}
			timer.Reset(s.deliver(ctx))
		}
	})
}
