package service

import (
	"context"
	"time"

	"template/internal/common"

	"github.com/gofiber/fiber/v3/log"
)

// StartCleanup removes the rows that no longer have any effect, at once and then
// every interval until ctx is cancelled: memberships and user nodes whose
// expires_at has passed, email tokens that are expired, or used and older than
// linkInterval (the one-link-per-minute rule still counts younger ones), and
// sessions past either of their expiries. Several replicas can run it at once;
// each delete only removes what is still there.
func (s *Service) StartCleanup(ctx context.Context, interval time.Duration) {
	common.Background.Go("Auth cleanup failed", func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			s.cleanup(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

// cleanup runs one round of StartCleanup and logs how many rows it removed. A
// failed delete is logged and does not stop the others. Expired grants no longer
// count, so removing them does not raise the permission version.
func (s *Service) cleanup(ctx context.Context) {
	grants, err := s.perms.repo.DeleteExpiredGrants(ctx)
	if err != nil {
		log.Errorw("Auth cleanup: deleting expired grants failed", "error", err)
	}
	tokens, err := s.tokens.DeleteSpentEmailTokens(ctx, linkInterval)
	if err != nil {
		log.Errorw("Auth cleanup: deleting spent email tokens failed", "error", err)
	}
	sessions, err := s.sessions.DeleteExpiredSessions(ctx)
	if err != nil {
		log.Errorw("Auth cleanup: deleting expired sessions failed", "error", err)
	}
	if grants > 0 || tokens > 0 || sessions > 0 {
		log.Infow("Auth cleanup removed rows", "expired_grants", grants, "email_tokens", tokens, "expired_sessions", sessions)
	}
}
