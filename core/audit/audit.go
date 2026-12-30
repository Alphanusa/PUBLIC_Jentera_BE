package audit

import (
	"context"
	"encoding/json"
	"maps"
	"time"

	"log/slog"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
)

// Repository is the audit log queries this service uses.
// *Repository satisfies it; tests use a fake.
type Repository interface {
	Create(ctx context.Context, log *Log) error
	DeleteBefore(ctx context.Context, before time.Time, batch int) (int64, error)
}

// writeTimeout bounds the write of one entry. It is short because the request
// waits for it: a slow database must not hold every login for the length of
// REQUEST_TIMEOUT_SECONDS.
const writeTimeout = 3 * time.Second

// Service writes and reads the security audit log.
type Service struct {
	repo Repository
}

// New creates the audit Service.
func New(repo Repository) *Service {
	return &Service{repo: repo}
}

// How an action ended.
const (
	Success = "success"
	Denied  = "denied" // refused by a person or a rule
	Failed  = "failed"
)

// Entry is what Record needs besides the request. A zero Outcome means Success, and
// a zero Actor the logged-in user of the request.
type Entry struct {
	Action  string
	Outcome string
	Actor   core.Ref
	Server  core.Ref
	Session core.Ref
	Details map[string]any
}

// Record writes one entry of the audit log. What an AI does carries its connection and
// chat in the details (core.WithVia). The client IP, user agent, and request ID
// come from ctx (core.RequestInfoFrom).
//
// The entry is written before Record returns, with a context detached from the
// request and a deadline of its own (writeTimeout), so a request whose deadline has
// passed still leaves its entry. Record reports no error: the action it records
// already happened, so the action still succeeds. When the write fails, the whole
// entry goes to the application log instead, so it can be inserted later.
func (s *Service) Record(ctx context.Context, e Entry) {
	if e.Outcome == "" {
		e.Outcome = Success
	}
	if e.Actor.ID == uuid.Nil {
		e.Actor = core.Actor(ctx)
	}
	info := core.RequestInfoFrom(ctx)
	entry := Log{
		ID:        core.NewID(),
		CreatedAt: time.Now(),
		Action:    e.Action,
		Outcome:   e.Outcome,
		IP:        info.IP,
		UserAgent: info.UserAgent,
		RequestID: info.RequestID,
		Details:   json.RawMessage(`{}`),
	}
	if via := core.ViaFrom(ctx); via.Connection.ID != uuid.Nil {
		// A copy: the caller may still use its map.
		e.Details = maps.Clone(e.Details)
		if e.Details == nil {
			e.Details = map[string]any{}
		}
		e.Details["connection"] = via.Connection
		if via.Chat != nil {
			e.Details["chat"] = via.Chat
		}
	}
	entry.ActorID, entry.ActorName = columns(e.Actor)
	entry.ServerID, entry.ServerName = columns(e.Server)
	entry.SessionID, entry.SessionName = columns(e.Session)
	if len(e.Details) > 0 {
		raw, err := json.Marshal(e.Details)
		if err != nil {
			slog.Error("Encoding audit details failed, recording the entry without them", "action", e.Action, "request_id", info.RequestID, "error", err)
		} else {
			entry.Details = raw
		}
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := s.repo.Create(ctx, &entry); err != nil {
		line, _ := json.Marshal(entry)
		slog.Error("Writing the audit log failed; the entry is in this line", "error", err, "user_agent", entry.UserAgent, "entry", string(line))
	}
}

// columns splits a Ref into nullable columns; a zero Ref is stored as NULL.
func columns(ref core.Ref) (*uuid.UUID, *string) {
	if ref.ID == uuid.Nil {
		return nil, nil
	}
	return &ref.ID, &ref.Name
}

// cleanupBatch is how many entries one delete statement of the cleanup removes.
const cleanupBatch = 5000

// StartCleanup deletes the entries older than retentionDays (AUDIT_RETENTION_DAYS),
// at once and then every interval until ctx is cancelled. Several replicas can run
// it at once; each delete only removes what is still there.
func (s *Service) StartCleanup(ctx context.Context, interval time.Duration, retentionDays int) {
	core.Background.Go("Audit cleanup failed", func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			s.cleanup(ctx, retentionDays)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

// cleanup runs one round of StartCleanup and logs how many entries it deleted. The
// cutoff is calendar days back from now (AddDate), which a large retention cannot
// overflow.
func (s *Service) cleanup(ctx context.Context, retentionDays int) {
	n, err := s.repo.DeleteBefore(ctx, time.Now().AddDate(0, 0, -retentionDays), cleanupBatch)
	if err != nil {
		slog.Error("Audit cleanup: deleting old entries failed", "deleted", n, "error", err)
		return
	}
	if n > 0 {
		slog.Info("Audit cleanup removed entries", "entries", n)
	}
}
