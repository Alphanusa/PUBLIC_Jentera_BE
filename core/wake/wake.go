// Package wake tells a chat that work it started is ready for it: an agent is done or asks
// something, a task has to be looked at, or a list of tasks is over. A chat cannot be
// called, so a notice waits here until the chat asks for it (Take), and is sent to the
// address where its app wants to hear of it, if the app gave one (Subscribe).
//
// A notice may not get lost on the way. What was not stored is found again (Deps.Ready), a
// failed delivery is tried for a day, one that the app took but the chat did not is sent
// once more, and a chat that lost an answer is told again. When none of that helps, a
// person hears of it (Deps.Unheard). What happened is in the history of the notice.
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
	// checkEvery is how often Jentera looks for notices that were not stored, among what
	// happened within checkBack.
	checkEvery = 5 * time.Minute
	checkBack  = 24 * time.Hour
	// unheardEvery is how often a person hears at most that a chat does not answer.
	unheardEvery = time.Hour
)

// What happens with a notice. Only these are in the history.
const (
	Sent       = "sent"        // the app took the delivery
	NotSent    = "failed"      // it did not; the detail is the reason
	GivenUp    = "given_up"    // it is no longer sent
	Taken      = "taken"       // the chat asked for it
	TakenAgain = "taken_again" // and once more, as if the first answer got lost
	Moved      = "moved"       // to another chat; the detail is the name of the one before
	Over       = "over"        // before the chat asked for it
)

// Itself is who saw a notice about something that the chat did itself.
const Itself = "itself"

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
	SeenBy       *string   // the wait that told the chat, or Itself
	CreatedAt    time.Time // when the object got its status
	SeenAt       *time.Time
	ConfirmedAt  *time.Time // when the chat went on with other work, so it knows
	ReplacedAt   *time.Time // when it was over before the chat asked for it
	Again        bool       // the chat was told twice
}

// Entry is one line of the history of a notice.
type Entry struct {
	ID        uuid.UUID
	NoticeID  uuid.UUID
	Event     string
	Detail    string
	CreatedAt time.Time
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
	Attempts       int // that failed since the app took it last
	Accepted       int // how often the app took it, while the chat did nothing with it
	NextAt         time.Time
}

// Repository keeps all of these.
type Repository interface {
	// Add stores a notice, ends the older ones about the same object, and makes a delivery at
	// next for every subscription of its chat. It returns core.ErrDuplicate when there is one
	// already for the same status since that time. If that one waits for another chat, it
	// moves to the chat of n.
	Add(ctx context.Context, n *Notice, next time.Time) error
	Notice(ctx context.Context, id uuid.UUID) (*Notice, error)
	// Notices returns those of a chat that nobody has seen, that the wait has, or that
	// another wait had before this one began and nothing confirmed. The oldest come first.
	Notices(ctx context.Context, chatID uuid.UUID, wait string, began time.Time) ([]Notice, error)
	// See marks notices of Notices as seen by the wait, and drops their deliveries.
	See(ctx context.Context, ids []uuid.UUID, wait string, began time.Time) error
	// Confirm marks what the chat has seen as known, and drops the deliveries that only wait
	// to see whether the chat woke up.
	Confirm(ctx context.Context, chatID uuid.UUID) error
	// End marks a notice as over, and drops its deliveries.
	End(ctx context.Context, id uuid.UUID) error
	// Move gives a chat the notices of another one that this does not know yet: those about
	// one object, or all when that is nil.
	Move(ctx context.Context, from *uuid.UUID, object *uuid.UUID, connectionID, to uuid.UUID, next time.Time) error
	Log(ctx context.Context, e *Entry) error

	Subscription(ctx context.Context, id string) (*Subscription, error)
	// SaveSubscription stores a new one, or everything of one that is there. Its deliveries
	// that failed are due now. A new one also gets what waits for the chat already.
	SaveSubscription(ctx context.Context, s *Subscription, isNew bool) error
	// Sent stores how the last delivery went.
	Sent(ctx context.Context, id string, problem *string, deliveredAt *time.Time) error
	// Lapsed reports whether the app of a chat took events before, and has no subscription
	// for it now.
	Lapsed(ctx context.Context, chatID uuid.UUID, now time.Time) (bool, error)
	// DeleteSubscription returns core.ErrNotFound when there is none.
	DeleteSubscription(ctx context.Context, id string) error
	DeleteOfConnection(ctx context.Context, connectionID uuid.UUID) error

	// Deliveries returns the next ones, the first due first.
	Deliveries(ctx context.Context, limit int) ([]Delivery, error)
	SaveDelivery(ctx context.Context, d *Delivery) error
	DeleteDelivery(ctx context.Context, id uuid.UUID) error

	// Clean deletes notices from before, and subscriptions that expired before now and have
	// nothing left to send.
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
	// Current reports whether a notice still says how things are.
	Current func(ctx context.Context, n *Notice) (bool, error)
	// Ready returns the notices that there should be for what happened since then. Their
	// CreatedAt is not later than that of the notice that was made when it happened.
	Ready func(ctx context.Context, since time.Time) ([]Notice, error)
	// Unheard tells a person that a chat does not take a notice.
	Unheard func(ctx context.Context, n *Notice)
	// Local is only for development: an app may be on this network and without TLS.
	Local bool
}

// Service keeps the notices.
type Service struct {
	Deps
	client *http.Client
	kick   chan struct{}

	mu      sync.Mutex
	changed chan struct{}           // closed at every notice
	unheard map[uuid.UUID]time.Time // by chat, when a person was told last
}

func New(deps Deps) *Service {
	return &Service{Deps: deps, client: core.PublicClient(sendTimeout, deps.Local), kick: make(chan struct{}, 1), changed: make(chan struct{}), unheard: map[uuid.UUID]time.Time{}}
}

// Add tells the chat of a notice. What fails is logged, and tried again with Ready.
func (s *Service) Add(ctx context.Context, n Notice) {
	ctx = context.WithoutCancel(ctx)
	n.ID, n.CreatedAt = core.NewID(), n.CreatedAt.Truncate(time.Microsecond) // as databases do
	if n.SeenBy != nil {
		now := time.Now()
		n.SeenAt, n.ConfirmedAt = &now, &now
	}
	err := s.Repo.Add(ctx, &n, time.Now().Add(grace))
	if errors.Is(err, core.ErrDuplicate) {
		return
	}
	if err != nil {
		slog.Error("Storing a notice for a chat failed", "chat_id", n.ChatID, "error", err)
		return
	}
	s.news()
}

// news wakes the waits, and the deliveries.
func (s *Service) news() {
	s.mu.Lock()
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Move gives a chat the notices about an object that now belongs to it. What fails is
// logged, and tried again with Ready.
func (s *Service) Move(ctx context.Context, object, connectionID, to uuid.UUID) {
	if err := s.move(ctx, nil, &object, connectionID, to); err != nil {
		slog.Error("Moving the notices to another chat failed", "object_id", object, "chat_id", to, "error", err)
	}
}

// MoveAll gives a chat all notices of a chat that it takes the place of.
func (s *Service) MoveAll(ctx context.Context, from, connectionID, to uuid.UUID) error {
	return s.move(ctx, &from, nil, connectionID, to)
}

func (s *Service) move(ctx context.Context, from, object *uuid.UUID, connectionID, to uuid.UUID) error {
	err := s.Repo.Move(ctx, from, object, connectionID, to, time.Now().Add(grace))
	s.news() // the wait of the chat before has nothing to wait for now
	return err
}

// Confirm tells that a chat does something, so that it heard what it was told.
func (s *Service) Confirm(ctx context.Context, chatID uuid.UUID) {
	if err := s.Repo.Confirm(ctx, chatID); err != nil {
		slog.Error("Confirming the notices of a chat failed", "chat_id", chatID, "error", err)
	}
}

// Changed returns a channel that is closed at the next notice.
func (s *Service) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// Take returns what the chat has to look at, and marks it as seen by the wait, a name that
// the caller made up when the wait began. The same wait gets the same answer again. A later
// one gets it again too, once, if the chat did nothing in between: the answer may not have
// arrived. Notices that are over already are left out.
func (s *Service) Take(ctx context.Context, chatID uuid.UUID, wait string, began time.Time) ([]Notice, error) {
	other := func(n Notice) bool { return n.SeenBy == nil || *n.SeenBy != wait }
	all, err := s.Repo.Notices(ctx, chatID, wait, began)
	if err != nil {
		return nil, err
	}
	if seen := slices.DeleteFunc(slices.Clone(all), other); len(seen) > 0 {
		return seen, nil
	}
	var ids []uuid.UUID
	for i := range all {
		ok, err := s.Current(ctx, &all[i])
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
	if err := s.Repo.See(ctx, ids, wait, began); err != nil {
		return nil, err
	}
	// Another wait may have been faster.
	all, err = s.Repo.Notices(ctx, chatID, wait, began)
	return slices.DeleteFunc(all, other), err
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
		timer, cleaned, checked := time.NewTimer(0), time.Time{}, time.Time{}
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
			if now := time.Now(); now.Sub(checked) > checkEvery {
				s.check(ctx, now.Add(-checkBack))
				checked = now
			}
			timer.Reset(s.deliver(ctx))
		}
	})
}

// check adds the notices that were lost: Jentera or its database stopped between a change
// and its notice, or the work went to another chat at that moment.
func (s *Service) check(ctx context.Context, since time.Time) {
	list, err := s.Ready(ctx, since)
	if err != nil {
		slog.Error("Looking for lost notices failed", "error", err)
		return
	}
	for i := range list {
		// It may be over since Ready looked, with a newer notice that must stay.
		if ok, err := s.Current(ctx, &list[i]); err == nil && ok {
			s.Add(ctx, list[i])
		}
	}
}

// giveUp ends a delivery that did not help, and tells a person.
func (s *Service) giveUp(ctx context.Context, n *Notice, d *Delivery) error {
	s.log(ctx, n.ID, GivenUp, "")
	s.tell(ctx, n)
	return s.Repo.DeleteDelivery(ctx, d.ID)
}

func (s *Service) tell(ctx context.Context, n *Notice) {
	now := time.Now()
	s.mu.Lock()
	again := now.Sub(s.unheard[n.ChatID]) < unheardEvery
	if !again {
		s.unheard[n.ChatID] = now
	}
	s.mu.Unlock()
	if !again {
		s.Unheard(ctx, n)
	}
}

// log adds to the history of a notice, which only people read.
func (s *Service) log(ctx context.Context, notice uuid.UUID, event, detail string) {
	if err := s.Repo.Log(ctx, &Entry{ID: core.NewID(), NoticeID: notice, Event: event, Detail: detail, CreatedAt: time.Now()}); err != nil {
		slog.Error("Storing the history of a notice failed", "notice_id", notice, "error", err)
	}
}
