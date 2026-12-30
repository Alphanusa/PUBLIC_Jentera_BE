package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"template/internal/common"
	authrepo "template/internal/modules/auth/repository"
	userrepo "template/internal/modules/user/repository"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

// fakeUserEmails finds users by email. Methods a test does not need fall through to
// the nil embedded interface and panic.
type fakeUserEmails struct {
	UserRepository
	byEmail map[string]*userrepo.User
}

func (f *fakeUserEmails) FindByEmail(_ context.Context, email string) (*userrepo.User, error) {
	if u, ok := f.byEmail[userrepo.NormalizeEmail(email)]; ok {
		return u, nil
	}
	return nil, gorm.ErrRecordNotFound
}

func (f *fakeUserEmails) FindByID(_ context.Context, id uuid.UUID) (*userrepo.User, error) {
	for _, u := range f.byEmail {
		if u.ID == id {
			copy := *u
			return &copy, nil
		}
	}
	return nil, gorm.ErrRecordNotFound
}

// fakeTokens records the tokens created, the token hashes used, and the password
// hashes set. Every token it uses belongs to user; a change_email token changes
// that user's email from old@example.com to new@example.com. With throttled, it
// creates nothing, as when a link went out less than the given wait ago.
type fakeTokens struct {
	TokenRepository
	user      uuid.UUID
	created   []authrepo.EmailToken
	used      []string
	passwords []string
	throttled bool
	wait      time.Duration
}

func (f *fakeTokens) CreateEmailToken(_ context.Context, token *authrepo.EmailToken, wait time.Duration) (bool, error) {
	f.wait = wait
	if f.throttled {
		return false, nil
	}
	f.created = append(f.created, *token)
	return true, nil
}

func (f *fakeTokens) VerifyEmail(_ context.Context, tokenHash string, _ time.Time) (uuid.UUID, error) {
	f.used = append(f.used, tokenHash)
	return f.user, nil
}

func (f *fakeTokens) ChangeEmail(_ context.Context, tokenHash string, _ time.Time) (authrepo.EmailChange, error) {
	f.used = append(f.used, tokenHash)
	return authrepo.EmailChange{UserID: f.user, OldEmail: "old@example.com", NewEmail: "new@example.com"}, nil
}

func (f *fakeTokens) ResetPassword(_ context.Context, tokenHash, passwordHash string, _ time.Time) (uuid.UUID, error) {
	f.used = append(f.used, tokenHash)
	f.passwords = append(f.passwords, passwordHash)
	return f.user, nil
}

// fakeMailer records the emails sent, or fails with err.
type fakeMailer struct {
	sent []common.Mail
	err  error
}

func (f *fakeMailer) Send(_ context.Context, mail common.Mail) error {
	f.sent = append(f.sent, mail)
	return f.err
}

// bumpCounter counts permission version bumps.
type bumpCounter struct {
	PermissionRepository
	bumps int
}

func (b *bumpCounter) BumpVersion(context.Context) error {
	b.bumps++
	return nil
}

func newEmailService(users ...*userrepo.User) (*Service, *fakeTokens, *fakeMailer) {
	byEmail := map[string]*userrepo.User{}
	for _, u := range users {
		byEmail[u.Email] = u
	}
	tokens, mailer := &fakeTokens{user: uuid.New()}, &fakeMailer{}
	perms := NewPermissions(&bumpCounter{}, nil, &fakeAudit{}, testCatalog, time.Hour)
	s := New(&fakeUserEmails{byEmail: byEmail}, nil, tokens, perms, common.NewCache(), mailer, &fakeAudit{}, Config{
		FrontendURL:    "https://app.example.com/",
		VerifyTokenTTL: 72 * time.Hour,
		ResetTokenTTL:  60 * time.Minute,
	})
	return s, tokens, mailer
}

// tokenFromLink returns the token of the link in an email's text.
func tokenFromLink(t *testing.T, text, prefix string) string {
	t.Helper()
	_, rest, ok := strings.Cut(text, prefix+"?token=")
	if !ok {
		t.Fatalf("no %s link in %q", prefix, text)
	}
	token, _, _ := strings.Cut(rest, "\n")
	return token
}

func TestSendVerification(t *testing.T) {
	user := &userrepo.User{Email: "budi@example.com", Name: "Budi <b>"}
	user.ID = uuid.New()
	s, tokens, mailer := newEmailService(user)

	before := time.Now()
	if err := s.sendVerification(t.Context(), user); err != nil {
		t.Fatal(err)
	}
	if len(tokens.created) != 1 || len(mailer.sent) != 1 {
		t.Fatalf("created %d tokens and sent %d emails, want 1 and 1", len(tokens.created), len(mailer.sent))
	}
	stored, mail := tokens.created[0], mailer.sent[0]
	if stored.UserID != user.ID || stored.Purpose != authrepo.PurposeVerify || stored.Email != user.Email {
		t.Errorf("stored token %+v, want the user's id and email with purpose verify", stored)
	}
	if exp := stored.ExpiresAt.Sub(before); exp < 72*time.Hour || exp > 72*time.Hour+time.Minute {
		t.Errorf("token expires %v after sending, want 72h", exp)
	}

	token := tokenFromLink(t, mail.Text, "https://app.example.com/verify-email")
	if len(token) != 43 || hashRefreshToken(token) != stored.TokenHash {
		t.Errorf("link token %q does not match the stored hash %q", token, stored.TokenHash)
	}
	if mail.To != user.Email || mail.Subject != "Confirm your email address" || !strings.Contains(mail.Text, "expires in 72 hours") ||
		!strings.Contains(mail.Text, "If you did not sign up") {
		t.Errorf("unexpected email %+v", mail)
	}
	if !strings.Contains(mail.HTML, "Budi &lt;b&gt;") || strings.Contains(mail.HTML, "<b>") {
		t.Errorf("the user's name is not escaped in the HTML: %s", mail.HTML)
	}
}

func TestResendVerificationOnlyForUnverifiedUsers(t *testing.T) {
	now := time.Now()
	pending := &userrepo.User{Email: "pending@example.com"}
	verified := &userrepo.User{Email: "verified@example.com", EmailVerifiedAt: &now}
	s, tokens, mailer := newEmailService(pending, verified)

	for _, email := range []string{"nobody@example.com", "verified@example.com", "Pending@Example.com"} {
		if err := s.resendVerification(t.Context(), email); err != nil {
			t.Fatalf("%s: %v", email, err)
		}
	}
	if len(tokens.created) != 1 || len(mailer.sent) != 1 || mailer.sent[0].To != "pending@example.com" {
		t.Fatalf("want one link, to the unverified user; created %d tokens, sent %+v", len(tokens.created), mailer.sent)
	}
}

func TestNoNewLinkWithinAMinute(t *testing.T) {
	user := &userrepo.User{Email: "pending@example.com"}
	s, tokens, mailer := newEmailService(user)
	tokens.throttled = true

	if err := s.resendVerification(t.Context(), user.Email); err != nil {
		t.Fatal(err)
	}
	if err := s.forgotPassword(t.Context(), user.Email); err != nil {
		t.Fatal(err)
	}
	if tokens.wait != time.Minute || len(mailer.sent) != 0 {
		t.Errorf("asked to wait %v and sent %d emails, want 1m and none", tokens.wait, len(mailer.sent))
	}
}

func TestVerifyEmailUsesTheTokenHash(t *testing.T) {
	s, tokens, _ := newEmailService()
	if err := s.VerifyEmail(t.Context(), "some-token"); err != nil {
		t.Fatal(err)
	}
	if len(tokens.used) != 1 || tokens.used[0] != hashRefreshToken("some-token") {
		t.Errorf("used %v, want the SHA-256 of the token", tokens.used)
	}
}

func TestForgotPassword(t *testing.T) {
	user := &userrepo.User{Email: "pending@example.com"} // not verified: the reset link also verifies
	s, tokens, mailer := newEmailService(user)

	before := time.Now()
	for _, email := range []string{"nobody@example.com", "pending@example.com"} {
		if err := s.forgotPassword(t.Context(), email); err != nil {
			t.Fatalf("%s: %v", email, err)
		}
	}
	if len(tokens.created) != 1 || len(mailer.sent) != 1 {
		t.Fatalf("created %d tokens and sent %d emails, want 1 and 1", len(tokens.created), len(mailer.sent))
	}
	stored, mail := tokens.created[0], mailer.sent[0]
	if exp := stored.ExpiresAt.Sub(before); stored.Purpose != authrepo.PurposeReset || exp < time.Hour || exp > time.Hour+time.Minute {
		t.Errorf("stored %s token expiring after %v, want reset after 1h", stored.Purpose, exp)
	}
	token := tokenFromLink(t, mail.Text, "https://app.example.com/reset-password")
	if hashRefreshToken(token) != stored.TokenHash || mail.Subject != "Reset your password" || !strings.Contains(mail.Text, "expires in 1 hour.") {
		t.Errorf("unexpected email %+v for token hash %s", mail, stored.TokenHash)
	}
}

// A reset ends the user's sessions (in the repository) but leaves the permission
// version alone: raising it would make every client of every user refresh, as
// often as anyone can ask for a reset link.
func TestResetPasswordStoresABcryptHashAndKeepsTheVersion(t *testing.T) {
	s, tokens, _ := newEmailService()
	if err := s.ResetPassword(t.Context(), "some-token", "new-password"); err != nil {
		t.Fatal(err)
	}
	if len(tokens.used) != 1 || tokens.used[0] != hashRefreshToken("some-token") {
		t.Fatalf("used %v, want the SHA-256 of the token", tokens.used)
	}
	if bcrypt.CompareHashAndPassword([]byte(tokens.passwords[0]), []byte("new-password")) != nil {
		t.Errorf("stored %q, want a bcrypt hash of the new password", tokens.passwords[0])
	}
	if bumps := s.perms.repo.(*bumpCounter).bumps; bumps != 0 {
		t.Errorf("permission version raised %d times, want never", bumps)
	}
}

func TestChangeEmailRefusesTheCurrentAndTakenAddresses(t *testing.T) {
	budi := &userrepo.User{BaseModel: common.BaseModel{ID: uuid.New()}, Email: "budi@example.com"}
	ani := &userrepo.User{BaseModel: common.BaseModel{ID: uuid.New()}, Email: "ani@example.com"}
	s, tokens, _ := newEmailService(budi, ani)

	_, err := s.ChangeEmail(t.Context(), budi.ID, uuid.New(), " Budi@Example.com")
	if got := validationFields(err); !slices.Equal(got, []string{"email:not_current"}) {
		t.Errorf("the current email in other case: fields = %v, want [email:not_current] (err %v)", got, err)
	}
	if _, err := s.ChangeEmail(t.Context(), budi.ID, uuid.New(), "ANI@example.com"); !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Errorf("another user's email: err = %v, want gorm.ErrDuplicatedKey (409)", err)
	}
	if _, err := s.ChangeEmail(t.Context(), uuid.New(), uuid.New(), "new@example.com"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("unknown user: err = %v, want gorm.ErrRecordNotFound", err)
	}
	if len(tokens.created) != 0 {
		t.Errorf("refused changes created %d tokens", len(tokens.created))
	}
}

func TestSendEmailChange(t *testing.T) {
	user := &userrepo.User{BaseModel: common.BaseModel{ID: uuid.New()}, Email: "budi@example.com", Name: "Budi <b>"}
	s, tokens, mailer := newEmailService(user)
	session := uuid.New()

	before := time.Now()
	if err := s.sendEmailChange(t.Context(), user, session, "budi.s@example.org"); err != nil {
		t.Fatal(err)
	}
	if len(tokens.created) != 1 || len(mailer.sent) != 2 {
		t.Fatalf("created %d tokens and sent %d emails, want 1 and 2", len(tokens.created), len(mailer.sent))
	}
	stored, link, notice := tokens.created[0], mailer.sent[0], mailer.sent[1]
	if stored.UserID != user.ID || stored.Purpose != authrepo.PurposeChangeEmail || stored.Email != "budi.s@example.org" {
		t.Errorf("stored token %+v, want the user's id with purpose change_email and the new address", stored)
	}
	// The link ends with the session that asked for it.
	if stored.SessionID == nil || *stored.SessionID != session {
		t.Errorf("stored token's session = %v, want %s", stored.SessionID, session)
	}
	if exp := stored.ExpiresAt.Sub(before); exp < 72*time.Hour || exp > 72*time.Hour+time.Minute {
		t.Errorf("token expires %v after sending, want 72h", exp)
	}

	token := tokenFromLink(t, link.Text, "https://app.example.com/confirm-email")
	if link.To != "budi.s@example.org" || hashRefreshToken(token) != stored.TokenHash || link.Subject != "Confirm your new email address" {
		t.Errorf("unexpected link email %+v for token hash %s", link, stored.TokenHash)
	}
	if notice.To != "budi@example.com" || notice.Subject != "Your email address is being changed" ||
		!strings.Contains(notice.Text, "to b***@example.org was requested") || strings.Contains(notice.Text+notice.HTML, "budi.s@") ||
		!strings.Contains(notice.Text, "change your password and remove the devices") {
		t.Errorf("unexpected notice %+v, want one to the old address naming the new one masked", notice)
	}
	if !strings.Contains(notice.HTML, "Budi &lt;b&gt;") {
		t.Errorf("the user's name is not escaped in the notice's HTML: %s", notice.HTML)
	}

	// Within a minute of the last link, neither the link nor the notice goes out.
	tokens.throttled = true
	if err := s.sendEmailChange(t.Context(), user, session, "budi.s@example.org"); err != nil || len(mailer.sent) != 2 {
		t.Errorf("throttled: err = %v and %d emails sent in all, want nil and still 2", err, len(mailer.sent))
	}
}

func TestConfirmEmailUsesTheTokenHash(t *testing.T) {
	s, tokens, _ := newEmailService()
	if err := s.ConfirmEmail(t.Context(), "some-token"); err != nil {
		t.Fatal(err)
	}
	if len(tokens.used) != 1 || tokens.used[0] != hashRefreshToken("some-token") {
		t.Errorf("used %v, want the SHA-256 of the token", tokens.used)
	}
}

func TestMaskEmail(t *testing.T) {
	for email, want := range map[string]string{
		"budi@example.com": "b***@example.com",
		"b@example.com":    "b***@example.com",
		"élise@example.fr": "é***@example.fr",
	} {
		if got := maskEmail(email); got != want {
			t.Errorf("maskEmail(%q) = %q, want %q", email, got, want)
		}
	}
}

func TestLoginRefusesUnverifiedEmailOnlyAfterThePassword(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("right-password"), bcrypt.MinCost)
	user := &userrepo.User{Email: "pending@example.com", Password: string(hash)}
	s, _, _ := newEmailService(user)

	if _, _, err := s.Login(t.Context(), user.Email, "wrong-password", "", "", ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("wrong password: %v, want ErrInvalidCredentials", err)
	}
	if _, _, err := s.Login(t.Context(), user.Email, "right-password", "", "", ""); !errors.Is(err, ErrEmailNotVerified) {
		t.Errorf("right password: %v, want ErrEmailNotVerified", err)
	}
}

// newNoMailService returns the lockout fixture (budi@example.com, verified, with
// a default group to join) for MAIL_PROVIDER=none, with the tokens and the
// mailer, which must stay unused.
func newNoMailService(t *testing.T) (*Service, *lockoutUsers, *fakeTokens, *fakeMailer) {
	t.Helper()
	s, users, _ := newLockoutService(t)
	repo := s.perms.repo.(*fakeRepo)
	id := uuid.New()
	repo.groups[id] = &authrepo.GroupDetail{Group: authrepo.Group{ID: id, Name: authrepo.DefaultGroup}}
	tokens, mailer := &fakeTokens{}, &fakeMailer{}
	s.tokens, s.mailer, s.cfg.NoMail = tokens, mailer, true
	return s, users, tokens, mailer
}

func TestWithoutEmailRegisterVerifiesAtOnce(t *testing.T) {
	s, users, tokens, mailer := newNoMailService(t)
	if err := s.Register(t.Context(), "ani@example.com", "password123", "Ani"); err != nil {
		t.Fatal(err)
	}
	if users.user.Email != "ani@example.com" || users.user.EmailVerifiedAt == nil || len(tokens.created) != 0 || len(mailer.sent) != 0 {
		t.Errorf("registered %s verified at %v, %d tokens, %d emails; want verified at once and nothing sent",
			users.user.Email, users.user.EmailVerifiedAt, len(tokens.created), len(mailer.sent))
	}
	// The user is stored with the default group, in the same call.
	if group, _ := s.perms.repo.FindGroupByName(t.Context(), authrepo.DefaultGroup); len(users.groups) != 1 || users.groups[0] != group.ID {
		t.Errorf("registered with the groups %v, want the default group %v", users.groups, group.ID)
	}
	if s.SendsEmail() {
		t.Error("SendsEmail() = true with MAIL_PROVIDER=none")
	}
}

// oneSession answers every refresh token with an active session of userID. A
// refresh deletes no sessions (the hourly cleanup does), so DeleteExpiredSessions
// falls through to the nil embedded interface and would panic.
type oneSession struct {
	lockoutSessions
	userID uuid.UUID
}

func (o oneSession) FindActiveSessionByTokenHash(context.Context, string) (*authrepo.Session, error) {
	return &authrepo.Session{ID: uuid.New(), UserID: o.userID, AbsoluteExpiresAt: time.Now().Add(time.Hour)}, nil
}
func (oneSession) RotateSession(context.Context, uuid.UUID, string, string, time.Time) (bool, error) {
	return true, nil
}

// A user left unverified before the switch to MAIL_PROVIDER=none could never
// verify, so login and refresh do not check it at all.
func TestWithoutEmailLoginAndRefreshSkipTheVerification(t *testing.T) {
	s, users, _, _ := newNoMailService(t)
	users.user.EmailVerifiedAt = nil
	s.sessions = oneSession{userID: users.user.ID}

	if _, _, err := s.Login(t.Context(), "budi@example.com", lockoutPassword, "", "", ""); err != nil {
		t.Errorf("login of an unverified user without email: err = %v, want a login", err)
	}
	if _, _, err := s.Refresh(t.Context(), "some-refresh-token"); err != nil {
		t.Errorf("refresh of an unverified user without email: err = %v, want new tokens", err)
	}

	// With email, the same user is refused (the control).
	s.cfg.NoMail = false
	if _, _, err := s.Refresh(t.Context(), "some-refresh-token"); !errors.Is(err, ErrInvalidRefreshToken) {
		t.Errorf("refresh of an unverified user with email: err = %v, want ErrInvalidRefreshToken", err)
	}
}

func TestWithoutEmailChangeEmailChangesAtOnce(t *testing.T) {
	s, users, tokens, mailer := newNoMailService(t)
	users.user.EmailVerifiedAt = nil

	changed, err := s.ChangeEmail(t.Context(), users.user.ID, uuid.New(), "Budi.S@Example.com")
	if err != nil || !changed {
		t.Fatalf("ChangeEmail = %v, %v; want changed", changed, err)
	}
	if users.user.Email != "budi.s@example.com" || users.user.EmailVerifiedAt == nil || users.newEmails != 1 {
		t.Errorf("stored %s verified at %v, saved as a new email %d times; want the new address, verified, once",
			users.user.Email, users.user.EmailVerifiedAt, users.newEmails)
	}
	if len(tokens.created) != 0 || len(mailer.sent) != 0 {
		t.Errorf("created %d tokens and sent %d emails, want none", len(tokens.created), len(mailer.sent))
	}
	if _, err := s.ChangeEmail(t.Context(), users.user.ID, uuid.New(), "budi.s@example.com"); validationFields(err) == nil {
		t.Errorf("the current email without email: err = %v, want the same 400", err)
	}
}

func TestBackgroundSurvivesAPanic(t *testing.T) {
	done := make(chan struct{})
	background(t.Context(), "test work", func(context.Context) error {
		defer close(done)
		panic("boom")
	})
	<-done
	// Without the recover the panic ends the test binary right here.
	time.Sleep(50 * time.Millisecond)
}

// At shutdown cmd/api waits for the work started in the background before it
// closes the database, so an email that is being sent still goes out.
func TestShutdownWaitsForBackgroundWork(t *testing.T) {
	// A BackgroundWork of the test's own: after Wait it starts nothing more.
	saved := common.Background
	common.Background = new(common.BackgroundWork)
	t.Cleanup(func() { common.Background = saved })

	release, finished := make(chan struct{}), make(chan struct{})
	background(t.Context(), "test work", func(context.Context) error {
		<-release
		close(finished)
		return nil
	})
	if common.Background.Wait(20 * time.Millisecond) {
		t.Fatal("Wait returned true while the work was still running")
	}
	close(release)
	if !common.Background.Wait(5 * time.Second) {
		t.Fatal("Wait timed out after the work was released")
	}
	select {
	case <-finished:
	default:
		t.Error("Wait returned before the work finished")
	}
}

func TestLifetime(t *testing.T) {
	for d, want := range map[time.Duration]string{
		72 * time.Hour:   "72 hours",
		time.Hour:        "1 hour",
		30 * time.Minute: "30 minutes",
		time.Minute:      "1 minute",
	} {
		if got := lifetime(d); got != want {
			t.Errorf("lifetime(%v) = %q, want %q", d, got, want)
		}
	}
}
