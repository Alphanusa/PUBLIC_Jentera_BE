package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"template/internal/common"
	"template/internal/common/permission"
	authrepo "template/internal/modules/auth/repository"
	userrepo "template/internal/modules/user/repository"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

// lockoutUsers holds one user and counts the lookups, so a test can see that a
// locked request does not reach the database or check the password; err fails
// every lookup, as a database that is down does, and duringLookup runs inside
// FindByEmail, as another request would meanwhile. groups are the groups the
// last user was created with; newEmails counts the saves with UpdateNewEmail.
type lockoutUsers struct {
	user         userrepo.User
	groups       []uuid.UUID
	lookups      atomic.Int64
	err          error
	duringLookup func()
	newEmails    int
}

func (u *lockoutUsers) Create(_ context.Context, user *userrepo.User, groupIDs []uuid.UUID) error {
	u.user, u.groups = *user, groupIDs
	return nil
}
func (u *lockoutUsers) Update(_ context.Context, user *userrepo.User, _ ...string) error {
	u.user = *user
	return nil
}
func (u *lockoutUsers) UpdateNewEmail(ctx context.Context, user *userrepo.User, columns ...string) error {
	u.newEmails++
	return u.Update(ctx, user, columns...)
}
func (u *lockoutUsers) FindByEmail(_ context.Context, email string) (*userrepo.User, error) {
	u.lookups.Add(1)
	if u.duringLookup != nil {
		u.duringLookup()
	}
	if u.err != nil {
		return nil, u.err
	}
	if userrepo.NormalizeEmail(email) != u.user.Email {
		return nil, gorm.ErrRecordNotFound
	}
	user := u.user
	return &user, nil
}
func (u *lockoutUsers) FindByID(_ context.Context, id uuid.UUID) (*userrepo.User, error) {
	u.lookups.Add(1)
	if u.err != nil {
		return nil, u.err
	}
	if id != u.user.ID {
		return nil, gorm.ErrRecordNotFound
	}
	user := u.user
	return &user, nil
}

// lockoutSessions accepts every session. Methods a test does not need fall
// through to the nil embedded interface and panic.
type lockoutSessions struct {
	SessionRepository
}

func (lockoutSessions) CreateSession(_ context.Context, session *authrepo.Session) error {
	session.ID = uuid.New()
	return nil
}

func (lockoutSessions) StartSudo(context.Context, uuid.UUID, uuid.UUID, time.Time) (bool, error) {
	return true, nil
}

const lockoutPassword = "right-password"

// newLockoutService returns a Service with budi@example.com (password
// lockoutPassword), the memory cache, and a clock the test moves with *now.
func newLockoutService(t *testing.T) (*Service, *lockoutUsers, *time.Time) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(lockoutPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	verified := time.Now()
	users := &lockoutUsers{user: userrepo.User{
		BaseModel:       common.BaseModel{ID: uuid.New()},
		Email:           "budi@example.com",
		Password:        string(hash),
		EmailVerifiedAt: &verified,
	}}
	repo, _ := newFakeRepo()
	s := New(users, lockoutSessions{}, nil, newTestPermissions(repo), common.NewCache(), nil, &fakeAudit{}, Config{
		SecretKey:      "test-secret",
		AccessTokenTTL: time.Minute,
	})
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	s.logins.now = func() time.Time { return now }
	s.sudos.now = func() time.Time { return now }
	return s, users, &now
}

// endWindow drops the attempts counted for key, as the end of their window would.
// The memory cache expires them on the real clock, not on the test's; outside
// tests the window, which starts at the first attempt, ends before the lock.
func endWindow(l *lockout, key string) {
	_ = l.cache.Delete(context.Background(), l.failuresKey(key))
}

// lockedFor returns how long err says to wait, or 0 when err is not a *LockedError.
func lockedFor(err error) time.Duration {
	var lerr *LockedError
	if errors.As(err, &lerr) {
		return lerr.RetryAfter
	}
	return 0
}

func TestLoginLocksAnEmailAfterFiveFailures(t *testing.T) {
	s, users, now := newLockoutService(t)
	ctx := context.Background()
	login := func(email, password string) error {
		_, _, err := s.Login(ctx, email, password, "", "", "")
		return err
	}

	// The email is counted the way users are looked up: trimmed and lower-cased.
	for i, email := range []string{"budi@example.com", "Budi@Example.com", " BUDI@example.com ", "budi@EXAMPLE.com", "budi@example.com"} {
		if err := login(email, "wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("failure %d: err = %v, want ErrInvalidCredentials", i+1, err)
		}
	}

	lookups := users.lookups.Load()
	err := login("budi@example.com", lockoutPassword)
	if got := lockedFor(err); got != lockoutDuration {
		t.Fatalf("right password after 5 failures: err = %v, want locked for %v", err, lockoutDuration)
	}
	if users.lookups.Load() != lookups {
		t.Error("a locked login looked the user up")
	}

	*now = now.Add(10*time.Minute + 500*time.Millisecond)
	if got := lockedFor(login("budi@example.com", lockoutPassword)); got != 5*time.Minute {
		t.Errorf("4m59.5s before the end: locked for %v, want 5m0s (rounded up)", got)
	}

	*now = now.Add(5 * time.Minute)
	endWindow(s.logins, "budi@example.com")
	if err := login("budi@example.com", lockoutPassword); err != nil {
		t.Fatalf("after the lock ended: err = %v, want a login", err)
	}
}

func TestLoginSuccessResetsTheCount(t *testing.T) {
	s, _, _ := newLockoutService(t)
	ctx := context.Background()
	login := func(password string) error {
		_, _, err := s.Login(ctx, "budi@example.com", password, "", "", "")
		return err
	}

	for i := 0; i < lockoutMaxFailures-1; i++ {
		_ = login("wrong-password")
	}
	if err := login(lockoutPassword); err != nil {
		t.Fatalf("right password after 4 failures: err = %v", err)
	}
	for i := 0; i < lockoutMaxFailures-1; i++ {
		if err := login("wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("failure %d after the reset: err = %v, want ErrInvalidCredentials", i+1, err)
		}
	}
	if err := login(lockoutPassword); err != nil {
		t.Fatalf("4 failures after a login are not a lock: err = %v", err)
	}
}

// A right password resets the count even when the email is not verified yet: the
// answer is 403 email_not_verified, but the password was not guessed.
func TestUnverifiedRightPasswordResetsTheCount(t *testing.T) {
	s, users, _ := newLockoutService(t)
	users.user.EmailVerifiedAt = nil
	ctx := context.Background()
	login := func(password string) error {
		_, _, err := s.Login(ctx, "budi@example.com", password, "", "", "")
		return err
	}

	for i := 0; i < lockoutMaxFailures-1; i++ {
		_ = login("wrong-password")
	}
	if err := login(lockoutPassword); !errors.Is(err, ErrEmailNotVerified) {
		t.Fatalf("right password, unverified: err = %v, want ErrEmailNotVerified", err)
	}
	for i := 0; i < lockoutMaxFailures-1; i++ {
		if err := login("wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("failure %d after the reset: err = %v, want ErrInvalidCredentials", i+1, err)
		}
	}
	if err := login(lockoutPassword); !errors.Is(err, ErrEmailNotVerified) {
		t.Fatalf("4 failures after a right password are not a lock: err = %v", err)
	}
}

func TestLoginLocksUnknownEmailsToo(t *testing.T) {
	s, _, _ := newLockoutService(t)
	ctx := context.Background()

	for i := 0; i < lockoutMaxFailures; i++ {
		if _, _, err := s.Login(ctx, "nobody@example.com", "wrong-password", "", "", ""); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("failure %d: err = %v, want ErrInvalidCredentials", i+1, err)
		}
	}
	_, _, err := s.Login(ctx, "nobody@example.com", "wrong-password", "", "", "")
	if got := lockedFor(err); got != lockoutDuration {
		t.Fatalf("unknown email after 5 failures: err = %v, want locked like an existing one", err)
	}
	if _, _, err := s.Login(ctx, "budi@example.com", lockoutPassword, "", "", ""); err != nil {
		t.Errorf("another email is not locked: err = %v", err)
	}
}

func TestSudoLocksAfterFiveWrongPasswords(t *testing.T) {
	s, users, now := newLockoutService(t)
	ctx := context.Background()
	userID := users.user.ID
	sudo := func(password string) error {
		_, _, err := s.Sudo(ctx, userID, uuid.New(), password)
		return err
	}
	changePassword := func(oldPassword string) error {
		return s.ChangePassword(ctx, userID, oldPassword, lockoutPassword, false)
	}

	// Wrong passwords on sudo and change-password share one count.
	for i := 0; i < lockoutMaxFailures-1; i++ {
		if err := sudo("wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("sudo failure %d: err = %v, want ErrInvalidCredentials", i+1, err)
		}
	}
	if err := changePassword("wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("change-password failure: err = %v, want ErrInvalidCredentials", err)
	}

	lookups := users.lookups.Load()
	if got := lockedFor(sudo(lockoutPassword)); got != lockoutDuration {
		t.Fatalf("sudo with the right password after 5 failures: locked for %v, want %v", got, lockoutDuration)
	}
	hash := users.user.Password
	if got := lockedFor(changePassword(lockoutPassword)); got != lockoutDuration {
		t.Fatalf("change-password with the right password during the lock: locked for %v, want %v", got, lockoutDuration)
	}
	if users.lookups.Load() != lookups || users.user.Password != hash {
		t.Error("a locked sudo or change-password looked the user up or changed the password")
	}

	// Login is not part of the sudo lock.
	if _, _, err := s.Login(ctx, "budi@example.com", lockoutPassword, "", "", ""); err != nil {
		t.Errorf("login during the sudo lock: err = %v, want a login", err)
	}

	*now = now.Add(lockoutDuration)
	endWindow(s.sudos, userID.String())
	if err := sudo(lockoutPassword); err != nil {
		t.Fatalf("sudo after the lock ended: err = %v", err)
	}
}

func TestSudoSuccessResetsTheCount(t *testing.T) {
	s, users, _ := newLockoutService(t)
	ctx := context.Background()
	sudo := func(password string) error {
		_, _, err := s.Sudo(ctx, users.user.ID, uuid.New(), password)
		return err
	}

	for i := 0; i < lockoutMaxFailures-1; i++ {
		_ = sudo("wrong-password")
	}
	if err := s.ChangePassword(ctx, users.user.ID, lockoutPassword, lockoutPassword, false); err != nil {
		t.Fatalf("change-password with the right password after 4 failures: err = %v", err)
	}
	for i := 0; i < lockoutMaxFailures-1; i++ {
		_ = sudo("wrong-password")
	}
	if err := sudo(lockoutPassword); err != nil {
		t.Fatalf("4 failures after a right password are not a lock: err = %v", err)
	}
}

func TestUnlockClearsTheLoginAndSudoLocks(t *testing.T) {
	s, users, _ := newLockoutService(t)
	ctx := context.Background()
	userID := users.user.ID
	login := func(password string) error {
		_, _, err := s.Login(ctx, "Budi@Example.com", password, "", "", "")
		return err
	}
	sudo := func(password string) error {
		_, _, err := s.Sudo(ctx, userID, uuid.New(), password)
		return err
	}
	for i := 0; i < lockoutMaxFailures; i++ {
		_ = login("wrong-password")
		_ = sudo("wrong-password")
	}
	if lockedFor(login(lockoutPassword)) == 0 || lockedFor(sudo(lockoutPassword)) == 0 {
		t.Fatal("login and sudo are not locked after 5 failures")
	}

	// Like replacing a password: only a caller who holds every permission of the
	// user (the fake gives every user note.*) may unlock them.
	reader := testCatalog.Resolve([]permission.Grant{{Node: "note.note.read", Value: true}})
	if err := s.Unlock(ctx, reader, userID); !isExceeds(err) {
		t.Fatalf("unlock by a caller with fewer permissions: err = %v, want exceeds_own_permissions", err)
	}
	if lockedFor(login(lockoutPassword)) == 0 || lockedFor(sudo(lockoutPassword)) == 0 {
		t.Fatal("a refused unlock lifted a lock")
	}
	if err := s.Unlock(ctx, root, uuid.New()); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("unlock an unknown user: err = %v, want gorm.ErrRecordNotFound", err)
	}

	if err := s.Unlock(ctx, root, userID); err != nil {
		t.Fatalf("unlock: err = %v", err)
	}
	// The counts are gone with the locks: 4 more failures do not lock again.
	for i := 0; i < lockoutMaxFailures-1; i++ {
		_ = login("wrong-password")
		_ = sudo("wrong-password")
	}
	if err := login(lockoutPassword); err != nil {
		t.Errorf("login after the unlock and 4 failures: err = %v, want a login", err)
	}
	if err := sudo(lockoutPassword); err != nil {
		t.Errorf("sudo after the unlock and 4 failures: err = %v, want sudo", err)
	}
}

// parallelAttempts runs n wrong-password attempts at once and reports how many
// were refused as locked and how many answered ErrInvalidCredentials.
func parallelAttempts(t *testing.T, n int, attempt func(i int) error) (locked, invalid int) {
	t.Helper()
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = attempt(i)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		switch {
		case lockedFor(err) > 0:
			locked++
		case errors.Is(err, ErrInvalidCredentials):
			invalid++
		default:
			t.Errorf("unexpected err = %v", err)
		}
	}
	return locked, invalid
}

// Each password check of a wrong password answers ErrInvalidCredentials, so their
// number is the number of checks. The user is read before an attempt is counted,
// so every attempt may read it.
func TestParallelLoginsGetAtMostFivePasswordChecks(t *testing.T) {
	s, _, _ := newLockoutService(t)
	ctx := context.Background()

	locked, invalid := parallelAttempts(t, 20, func(int) error {
		_, _, err := s.Login(ctx, "budi@example.com", "wrong-password", "", "", "")
		return err
	})
	if invalid > lockoutMaxFailures || locked != 20-invalid {
		t.Errorf("20 parallel wrong logins: %d password checks (ErrInvalidCredentials), %d locked; want at most %d checks and the rest locked",
			invalid, locked, lockoutMaxFailures)
	}
	if _, _, err := s.Login(ctx, "budi@example.com", lockoutPassword, "", "", ""); lockedFor(err) == 0 {
		t.Errorf("right password after the parallel attempts: err = %v, want locked", err)
	}
}

// A sixth login that arrives while five are still being checked is refused, but
// sets no lock: when those five had the right password, the account stays open.
func TestParallelRightPasswordsDoNotLock(t *testing.T) {
	s, _, _ := newLockoutService(t)
	ctx := context.Background()
	const email = "budi@example.com"

	for i := range lockoutMaxFailures { // counted, not answered yet
		if _, err := s.logins.attempt(ctx, email); err != nil {
			t.Fatalf("attempt %d: err = %v", i+1, err)
		}
	}
	_, err := s.logins.attempt(ctx, email)
	if got := lockedFor(err); got == 0 || got > time.Second {
		t.Errorf("sixth attempt while five are checked: err = %v, want refused, to retry within a second", err)
	}
	s.logins.reset(ctx, email) // the five had the right password
	if _, _, err := s.Login(ctx, email, lockoutPassword, "", "", ""); err != nil {
		t.Errorf("login after parallel right passwords: err = %v, want a login, no lock", err)
	}
}

// A fifth wrong attempt that was counted before the owner's right one, and is
// answered after it, does not lock the owner out: the right password reset the
// count meanwhile. Without the reset it locks, as always.
func TestFifthFailureAfterTheOwnersLoginDoesNotLock(t *testing.T) {
	s, _, _ := newLockoutService(t)
	ctx := context.Background()
	const email = "budi@example.com"
	for range lockoutMaxFailures - 2 {
		n, _ := s.logins.attempt(ctx, email)
		s.logins.fail(ctx, email, n)
	}

	owner, _ := s.logins.attempt(ctx, email)    // 4th, right password
	attacker, _ := s.logins.attempt(ctx, email) // 5th, wrong password
	if owner != lockoutMaxFailures-1 || attacker != lockoutMaxFailures {
		t.Fatalf("attempts counted %d and %d, want %d and %d", owner, attacker, lockoutMaxFailures-1, lockoutMaxFailures)
	}
	s.logins.reset(ctx, email) // the owner's right password is checked first
	s.logins.fail(ctx, email, attacker)
	if _, _, err := s.Login(ctx, email, lockoutPassword, "", "", ""); err != nil {
		t.Errorf("login after the owner's right password and a late fifth failure: err = %v, want a login", err)
	}

	// The control: five failures in a row lock.
	for range lockoutMaxFailures {
		n, _ := s.logins.attempt(ctx, email)
		s.logins.fail(ctx, email, n)
	}
	if _, _, err := s.Login(ctx, email, lockoutPassword, "", "", ""); lockedFor(err) == 0 {
		t.Errorf("after five failures: err = %v, want locked", err)
	}
}

func TestParallelSudoGetsAtMostFivePasswordChecks(t *testing.T) {
	s, users, _ := newLockoutService(t)
	ctx := context.Background()
	userID := users.user.ID

	// Sudo and change-password share the count, also in parallel.
	locked, invalid := parallelAttempts(t, 20, func(i int) error {
		if i%2 == 0 {
			_, _, err := s.Sudo(ctx, userID, uuid.New(), "wrong-password")
			return err
		}
		return s.ChangePassword(ctx, userID, "wrong-password", lockoutPassword, false)
	})
	if invalid > lockoutMaxFailures || locked != 20-invalid {
		t.Errorf("20 parallel wrong sudo and change-password: %d password checks (ErrInvalidCredentials), %d locked; want at most %d checks and the rest locked",
			invalid, locked, lockoutMaxFailures)
	}
}

// A login that passes the lock check and is locked while it reads the user is
// refused without a password check, also when the count started over meanwhile
// (the window of the count ends before the lock does).
func TestLoginLockedWhileReadingTheUserIsRefused(t *testing.T) {
	s, users, _ := newLockoutService(t)
	ctx := context.Background()
	const email = "budi@example.com"
	users.duringLookup = func() {
		s.logins.lock(ctx, email)
		endWindow(s.logins, email)
	}
	_, _, err := s.Login(ctx, email, lockoutPassword, "", "", "")
	if got := lockedFor(err); got != lockoutDuration {
		t.Errorf("login locked while reading the user: err = %v, want locked for %v", err, lockoutDuration)
	}
}

// An attempt that fails on the database checks no password, so it uses up none of
// the checks: once the database is back, the owner still has all five.
func TestAttemptsThatFailOnTheDatabaseAreNotCounted(t *testing.T) {
	s, users, _ := newLockoutService(t)
	ctx := context.Background()
	userID := users.user.ID
	login := func(password string) error {
		_, _, err := s.Login(ctx, "budi@example.com", password, "", "", "")
		return err
	}
	sudo := func(password string) error {
		_, _, err := s.Sudo(ctx, userID, uuid.New(), password)
		return err
	}
	changePassword := func(oldPassword string) error {
		return s.ChangePassword(ctx, userID, oldPassword, lockoutPassword, false)
	}

	down := errors.New("database is down")
	users.err = down
	for i := range lockoutMaxFailures + 1 {
		if err := login("wrong-password"); !errors.Is(err, down) {
			t.Fatalf("login %d while the database is down: err = %v, want the database error", i+1, err)
		}
		if err := sudo("wrong-password"); !errors.Is(err, down) {
			t.Fatalf("sudo %d while the database is down: err = %v, want the database error", i+1, err)
		}
		if err := changePassword("wrong-password"); !errors.Is(err, down) {
			t.Fatalf("change-password %d while the database is down: err = %v, want the database error", i+1, err)
		}
	}

	users.err = nil
	for i := range lockoutMaxFailures - 1 {
		if err := login("wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("login failure %d after the database is back: err = %v, want ErrInvalidCredentials", i+1, err)
		}
		if err := sudo("wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("sudo failure %d after the database is back: err = %v, want ErrInvalidCredentials", i+1, err)
		}
	}
	if err := login(lockoutPassword); err != nil {
		t.Errorf("login after 4 wrong passwords: err = %v, want a login", err)
	}
	if err := sudo(lockoutPassword); err != nil {
		t.Errorf("sudo after 4 wrong passwords: err = %v, want sudo", err)
	}
}
