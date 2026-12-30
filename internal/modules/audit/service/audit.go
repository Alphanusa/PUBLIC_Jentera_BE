package service

import (
	"context"
	"encoding/json"
	"time"

	"template/internal/common"
	repository "template/internal/modules/audit/repository"

	"github.com/gofiber/fiber/v3/log"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Repository is the audit log queries this service uses.
// *repository.Repository satisfies it; tests use a fake.
type Repository interface {
	Create(ctx context.Context, log *repository.Log) error
	DeleteBefore(ctx context.Context, before time.Time, batch int) (int64, error)
	ListQuery(filter repository.Filter) *gorm.DB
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

// Record writes one entry of the audit log: action (such as "auth.login_failed"),
// the user who acted and the user it affected (uuid.Nil for none), and details,
// which must never hold a password, token, link, or token hash. The client IP, user
// agent, and request ID come from ctx (common.RequestInfoFrom).
//
// The entry is written before Record returns, with a context detached from the
// request and a deadline of its own (writeTimeout), so a request whose deadline has
// passed still leaves its entry. Record reports no error: the action it records
// already happened, so the action still succeeds. When the write fails, the whole
// entry goes to the application log instead, so it is not lost while that log is
// kept and can be inserted later.
func (s *Service) Record(ctx context.Context, action string, actor, target uuid.UUID, details map[string]any) {
	info := common.RequestInfoFrom(ctx)
	entry := repository.Log{
		CreatedAt: time.Now(),
		Action:    action,
		ActorID:   optional(actor),
		TargetID:  optional(target),
		IP:        info.IP,
		UserAgent: info.UserAgent,
		RequestID: info.RequestID,
		Details:   json.RawMessage(`{}`),
	}
	if len(details) > 0 {
		raw, err := json.Marshal(details)
		if err != nil {
			log.Errorw("Encoding audit details failed, recording the entry without them", "action", action, "request_id", info.RequestID, "error", err)
		} else {
			entry.Details = raw
		}
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := s.repo.Create(ctx, &entry); err != nil {
		// Every column but the id, so the entry can be inserted later from this line;
		// details holds no secret (see above).
		log.Errorw("Writing the audit log failed; the entry is in this line", "error", err,
			"created_at", entry.CreatedAt.UTC().Format(time.RFC3339Nano), "action", action,
			"actor_id", entry.ActorID, "target_id", entry.TargetID, "ip", entry.IP,
			"user_agent", entry.UserAgent, "request_id", entry.RequestID, "details", string(entry.Details))
	}
}

// optional turns uuid.Nil into nil, which is stored as NULL.
func optional(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

// ListQuery returns the query of the entries that match filter, for
// common.Paginate (which adds the created_at range and the order, newest first).
func (s *Service) ListQuery(filter repository.Filter) *gorm.DB {
	return s.repo.ListQuery(filter)
}

// cleanupBatch is how many entries one delete statement of the cleanup removes.
const cleanupBatch = 5000

// StartCleanup deletes the entries older than retentionDays (AUDIT_RETENTION_DAYS),
// at once and then every interval until ctx is cancelled. Several replicas can run
// it at once; each delete only removes what is still there.
func (s *Service) StartCleanup(ctx context.Context, interval time.Duration, retentionDays int) {
	common.Background.Go("Audit cleanup failed", func() {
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
		log.Errorw("Audit cleanup: deleting old entries failed", "deleted", n, "error", err)
		return
	}
	if n > 0 {
		log.Infow("Audit cleanup removed entries", "entries", n)
	}
}
