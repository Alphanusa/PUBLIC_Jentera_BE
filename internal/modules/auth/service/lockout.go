package service

import (
	"context"
	"errors"
	"strconv"
	"time"

	"template/internal/common"
	"template/internal/common/permission"
	userrepo "template/internal/modules/user/repository"

	"github.com/gofiber/fiber/v3/log"
	"github.com/google/uuid"
)

// The lockout rule: the lockoutMaxFailures-th wrong password within
// lockoutWindow locks the key for lockoutDuration.
const (
	lockoutMaxFailures = 5
	lockoutWindow      = 15 * time.Minute
	lockoutDuration    = 15 * time.Minute
)

// LockedError is returned while too many wrong passwords keep the key locked, or
// while parallel attempts still being checked take up the checks; the password
// was not checked. RetryAfter is how long the lock still lasts (or
// busyRetryAfter), rounded up to whole seconds for the Retry-After header.
type LockedError struct {
	RetryAfter time.Duration
}

func (e *LockedError) Error() string {
	return "locked after too many wrong passwords"
}

// lockout counts password attempts per key (an email, a user ID) in the cache.
// A request first checks the lock (check), then reads what its password check
// needs from the database, and then counts the attempt (attempt), right before
// the password is checked: so parallel requests cannot get more than
// lockoutMaxFailures checks, a locked request does not look the user up, and a
// request that fails on the database checks no password and is not counted. A
// right password resets the count. The lock stores its release time as the
// value, so a locked request learns when to retry. A cache error never refuses a
// request: it is logged and the request goes on unlocked and uncounted, as the
// rate limiter does.
type lockout struct {
	cache common.CacheProvider
	name  string // "login" or "sudo", part of the cache keys
	now   func() time.Time
}

func newLockout(cache common.CacheProvider, name string) *lockout {
	return &lockout{cache: cache, name: name, now: time.Now}
}

func (l *lockout) failuresKey(key string) string { return "lockout:" + l.name + ":failures:" + key }
func (l *lockout) lockKey(key string) string     { return "lockout:" + l.name + ":until:" + key }

// check returns a *LockedError while key is locked, and nil otherwise.
func (l *lockout) check(ctx context.Context, key string) error {
	value, err := l.cache.Get(ctx, l.lockKey(key))
	if errors.Is(err, common.ErrCacheMiss) {
		return nil
	}
	if err != nil {
		log.Warnw("Reading the lockout failed, allowing the attempt", "lockout", l.name, "error", err)
		return nil
	}
	until, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		log.Warnw("Lockout value is not a time, allowing the attempt", "lockout", l.name, "error", err)
		return nil
	}
	left := until.Sub(l.now())
	if left <= 0 {
		return nil
	}
	return &LockedError{RetryAfter: (left + time.Second - 1).Truncate(time.Second)}
}

// busyRetryAfter is what an attempt refused because parallel attempts take up
// the checks is told to wait: those finish within it, and then either the last of
// them has locked the key (all wrong) or one has reset the count (a right one).
const busyRetryAfter = time.Second

// attempt counts an attempt for key right before its password is checked, after
// check, and returns its number within lockoutWindow (0 when the cache failed).
// It returns a *LockedError, and the password must not be checked, while key is
// locked or when parallel attempts still being checked already take up the
// lockoutMaxFailures checks. The latter sets no lock: only a real
// lockoutMaxFailures-th wrong password does (fail), so parallel logins with the
// right password do not lock the account.
func (l *lockout) attempt(ctx context.Context, key string) (int64, error) {
	n, err := l.cache.Incr(ctx, l.failuresKey(key), lockoutWindow)
	if err != nil {
		log.Warnw("Counting an attempt failed, allowing it", "lockout", l.name, "error", err)
		return 0, nil
	}
	// The key may have been locked since check, while the caller read the user;
	// the count may then have started over, as its window ends before the lock.
	if err := l.check(ctx, key); err != nil {
		return 0, err
	}
	if n > lockoutMaxFailures {
		return 0, &LockedError{RetryAfter: busyRetryAfter}
	}
	return n, nil
}

// fail records that attempt n of key had a wrong password; the
// lockoutMaxFailures-th locks key, unless a right password reset the count while
// it was being checked (the count is then below the limit): the owner who just
// logged in is not locked out by a wrong attempt counted before them. The count
// is not reset by the lock: its window began at the first attempt, so it ends
// before the lock does. When the count cannot be read, it locks, as before.
func (l *lockout) fail(ctx context.Context, key string, n int64) {
	if n != lockoutMaxFailures {
		return
	}
	value, err := l.cache.Get(ctx, l.failuresKey(key))
	switch {
	case errors.Is(err, common.ErrCacheMiss):
		return
	case err != nil:
		log.Warnw("Reading the attempts failed, locking anyway", "lockout", l.name, "error", err)
	default:
		if count, err := strconv.ParseInt(value, 10, 64); err == nil && count < lockoutMaxFailures {
			return
		}
	}
	l.lock(ctx, key)
}

// lock locks key for lockoutDuration.
func (l *lockout) lock(ctx context.Context, key string) {
	until := l.now().Add(lockoutDuration)
	if err := l.cache.Set(ctx, l.lockKey(key), until.Format(time.RFC3339Nano), lockoutDuration); err != nil {
		log.Warnw("Setting the lockout failed", "lockout", l.name, "error", err)
	}
}

// reset forgets the attempts counted for key, after a right password.
func (l *lockout) reset(ctx context.Context, key string) {
	if err := l.cache.Delete(ctx, l.failuresKey(key)); err != nil {
		log.Warnw("Resetting the attempts failed", "lockout", l.name, "error", err)
	}
}

// clear forgets the attempts counted for key and lifts its lock. Unlike reset, it
// reports a cache error: an admin asked for it and must learn that it failed.
func (l *lockout) clear(ctx context.Context, key string) error {
	return errors.Join(l.cache.Delete(ctx, l.failuresKey(key)), l.cache.Delete(ctx, l.lockKey(key)))
}

// Unlock lifts the login lock of the user's email and the sudo lock of the user,
// and forgets their counted attempts, for an admin
// (DELETE /v1/auth/users/:id/lockout). Like replacing the user's password, it is
// refused (*common.ForbiddenError) unless actor holds every permission of the
// user. Only the lock of the user's current email, normalized as login does, is
// lifted: a lock on an address the user had before an email change runs out on
// its own, within lockoutDuration (15 minutes). With CACHE_PROVIDER=memory only
// this instance's counts and locks are cleared. The audit log gets auth.unlocked,
// with the caller of the request (common.UserID) as the actor.
func (s *Service) Unlock(ctx context.Context, actor permission.Set, userID uuid.UUID) error {
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		return err
	}
	if err := s.perms.CanManage(ctx, actor, userID); err != nil {
		return err
	}
	err = errors.Join(
		s.logins.clear(ctx, userrepo.NormalizeEmail(user.Email)),
		s.sudos.clear(ctx, userID.String()),
	)
	if err != nil {
		return err
	}
	s.audit.Record(ctx, "auth.unlocked", common.UserID(ctx), userID, nil)
	return nil
}
