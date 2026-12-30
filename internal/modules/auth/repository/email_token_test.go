package repository

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// newToken returns an unsaved email token of the user, valid for an hour, and
// its hash.
func newToken(userID uuid.UUID, purpose, email string) (*EmailToken, string) {
	hash := newHash()
	return &EmailToken{UserID: userID, Purpose: purpose, Email: email, TokenHash: hash, ExpiresAt: at(time.Hour)}, hash
}

// createToken stores a token through CreateEmailToken, which allows one per minute.
func createToken(t *testing.T, repo *Repository, token *EmailToken) bool {
	t.Helper()
	created, err := repo.CreateEmailToken(t.Context(), token, time.Minute)
	if err != nil {
		t.Fatalf("CreateEmailToken: %v", err)
	}
	return created
}

func TestEmailTokenWorksOnce(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	userID, email := createUser(t, db)
	token, hash := newToken(userID, PurposeVerify, email)
	if !createToken(t, repo, token) {
		t.Fatal("first token not created")
	}

	if got, err := repo.VerifyEmail(ctx, hash, time.Now()); err != nil || got != userID {
		t.Fatalf("VerifyEmail = %v, %v; want the token's user %v", got, err, userID)
	}
	var verified bool
	if err := db.Raw(`SELECT email_verified_at IS NOT NULL FROM "user".users WHERE id = ?`, userID).Scan(&verified).Error; err != nil {
		t.Fatal(err)
	}
	if !verified {
		t.Error("email not marked verified")
	}
	if _, err := repo.VerifyEmail(ctx, hash, time.Now()); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("second use: %v, want ErrInvalidToken", err)
	}
}

func TestEmailTokenRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		token func(token *EmailToken) // changes the token before it is saved
		user  string                  // SQL run on the user before the token is used
	}{
		{"expired", func(token *EmailToken) { token.ExpiresAt = at(-time.Hour) }, ""},
		{"for another purpose", func(token *EmailToken) { token.Purpose = PurposeReset }, ""},
		{"sent to an old address", nil, `UPDATE "user".users SET email = 'new-' || email WHERE id = ?`},
		{"of a deleted user", nil, `UPDATE "user".users SET deleted_at = now() WHERE id = ?`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, db := setup(t)
			userID, email := createUser(t, db)
			token, hash := newToken(userID, PurposeVerify, email)
			if tc.token != nil {
				tc.token(token)
			}
			if !createToken(t, repo, token) {
				t.Fatal("token not created")
			}
			if tc.user != "" {
				if err := db.Exec(tc.user, userID).Error; err != nil {
					t.Fatal(err)
				}
			}
			if _, err := repo.VerifyEmail(t.Context(), hash, time.Now()); !errors.Is(err, ErrInvalidToken) {
				t.Errorf("VerifyEmail: %v, want ErrInvalidToken", err)
			}
		})
	}
}

// A user gets one link per purpose a minute, and a new link replaces the older
// one of the same purpose.
func TestOnlyTheNewestEmailLinkWorks(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	userID, email := createUser(t, db)

	first, firstHash := newToken(userID, PurposeVerify, email)
	if !createToken(t, repo, first) {
		t.Fatal("first token not created")
	}
	tooSoon, tooSoonHash := newToken(userID, PurposeVerify, email)
	if createToken(t, repo, tooSoon) {
		t.Error("a second token within a minute was created")
	}
	if _, err := repo.VerifyEmail(ctx, tooSoonHash, time.Now()); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("the refused token works: %v", err)
	}
	reset, _ := newToken(userID, PurposeReset, email)
	if !createToken(t, repo, reset) {
		t.Error("a token of another purpose was refused")
	}

	// A minute later.
	if err := db.Model(&EmailToken{}).Where("id = ?", first.ID).Update("created_at", at(-2*time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	newest, newestHash := newToken(userID, PurposeVerify, email)
	if !createToken(t, repo, newest) {
		t.Fatal("a token after a minute was refused")
	}
	if _, err := repo.VerifyEmail(ctx, firstHash, time.Now()); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("the older link: %v, want ErrInvalidToken", err)
	}
	if _, err := repo.VerifyEmail(ctx, newestHash, time.Now()); err != nil {
		t.Errorf("the newest link: %v", err)
	}
	var resets int64
	if err := db.Model(&EmailToken{}).Where("id = ?", reset.ID).Count(&resets).Error; err != nil {
		t.Fatal(err)
	}
	if resets != 1 {
		t.Error("the reset token was deleted by a verify token")
	}
}

func TestResetPasswordEndsSessions(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	userID, email := createUser(t, db)
	if err := repo.CreateSession(ctx, newSession(userID, time.Hour, 24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	token, hash := newToken(userID, PurposeReset, email)
	if !createToken(t, repo, token) {
		t.Fatal("token not created")
	}

	if got, err := repo.ResetPassword(ctx, hash, "new-hash", time.Now()); err != nil || got != userID {
		t.Fatalf("ResetPassword = %v, %v; want the token's user %v", got, err, userID)
	}
	var user struct {
		Password string
		Verified bool
		Sessions int
	}
	err := db.Raw(`SELECT password, email_verified_at IS NOT NULL AS verified,
		(SELECT count(*) FROM auth.sessions WHERE user_id = u.id) AS sessions
		FROM "user".users u WHERE id = ?`, userID).Scan(&user).Error
	if err != nil {
		t.Fatal(err)
	}
	if user.Password != "new-hash" || !user.Verified || user.Sessions != 0 {
		t.Errorf("after the reset: %+v, want the new password, verified, and no sessions", user)
	}
}

// The change_email link sets the new address in a transaction: while another user
// has the address it fails and the link stays usable.
func TestChangeEmail(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	userID, oldEmail := createUser(t, db)
	otherID, _ := createUser(t, db)
	newEmail := "new-" + uuid.NewString() + "@example.com"
	session := newSession(userID, time.Hour, 24*time.Hour)
	createSessions(t, repo, session)
	verify, _ := newToken(userID, PurposeVerify, oldEmail)
	change, hash := newToken(userID, PurposeChangeEmail, newEmail)
	change.SessionID = &session.ID
	for _, token := range []*EmailToken{verify, change} {
		if !createToken(t, repo, token) {
			t.Fatal("token not created")
		}
	}
	emailOf := func(id uuid.UUID) string {
		var email string
		if err := db.Raw(`SELECT email FROM "user".users WHERE id = ?`, id).Scan(&email).Error; err != nil {
			t.Fatal(err)
		}
		return email
	}

	// Another user took the address meanwhile, in other letter case.
	if err := db.Exec(`UPDATE "user".users SET email = ? WHERE id = ?`, strings.ToUpper(newEmail), otherID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ChangeEmail(ctx, hash, time.Now()); !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("ChangeEmail to a taken address: %v, want gorm.ErrDuplicatedKey", err)
	}
	if got := emailOf(userID); got != oldEmail {
		t.Errorf("email = %q after the failed change, want %q", got, oldEmail)
	}

	// The other user is deleted: the address is free again, and the same link works.
	if err := db.Exec(`UPDATE "user".users SET deleted_at = now() WHERE id = ?`, otherID).Error; err != nil {
		t.Fatal(err)
	}
	got, err := repo.ChangeEmail(ctx, hash, time.Now())
	if err != nil {
		t.Fatalf("ChangeEmail: %v", err)
	}
	if want := (EmailChange{UserID: userID, OldEmail: oldEmail, NewEmail: newEmail}); got != want {
		t.Errorf("ChangeEmail = %+v, want %+v", got, want)
	}
	if got := emailOf(userID); got != newEmail {
		t.Errorf("email = %q, want %q", got, newEmail)
	}
	var left []uuid.UUID
	if err := db.Model(&EmailToken{}).Where("user_id = ?", userID).Pluck("id", &left).Error; err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(left, []uuid.UUID{change.ID}) {
		t.Errorf("tokens left = %v, want only the used change_email token (the verify link went to the old address)", left)
	}
	if _, err := repo.ChangeEmail(ctx, hash, time.Now()); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("second use: %v, want ErrInvalidToken", err)
	}
}

// A change_email link dies with the session that asked for it, however that
// session ends, so recovering an account also ends an email change asked for from
// a stolen session. Ending another session keeps it, and a link stored before
// links had a session keeps working.
func TestChangeEmailLinkEndsWithItsSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, repo *Repository, userID uuid.UUID, email string, session *Session) error
		dies bool
	}{
		{"password reset", func(t *testing.T, repo *Repository, userID uuid.UUID, email string, _ *Session) error {
			reset, hash := newToken(userID, PurposeReset, email)
			if !createToken(t, repo, reset) {
				t.Fatal("reset token not created")
			}
			_, err := repo.ResetPassword(t.Context(), hash, "new-hash", time.Now())
			return err
		}, true},
		{"logout of every device", func(t *testing.T, repo *Repository, userID uuid.UUID, _ string, _ *Session) error {
			return repo.DeleteSessionsByUser(t.Context(), userID)
		}, true},
		{"revoking the device", func(t *testing.T, repo *Repository, userID uuid.UUID, _ string, session *Session) error {
			return repo.DeleteUserSession(t.Context(), session.ID, userID)
		}, true},
		{"logout", func(t *testing.T, repo *Repository, _ uuid.UUID, _ string, session *Session) error {
			_, err := repo.DeleteSessionByTokenHash(t.Context(), session.TokenHash)
			return err
		}, true},
		{"revoking another device", func(t *testing.T, repo *Repository, userID uuid.UUID, _ string, _ *Session) error {
			other := newSession(userID, time.Hour, 24*time.Hour)
			createSessions(t, repo, other)
			return repo.DeleteUserSession(t.Context(), other.ID, userID)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, db := setup(t)
			userID, email := createUser(t, db)
			session := newSession(userID, time.Hour, 24*time.Hour)
			createSessions(t, repo, session)
			change, hash := newToken(userID, PurposeChangeEmail, "new-"+uuid.NewString()+"@example.com")
			change.SessionID = &session.ID
			if !createToken(t, repo, change) {
				t.Fatal("change_email token not created")
			}

			if err := tc.end(t, repo, userID, email, session); err != nil {
				t.Fatal(err)
			}
			_, err := repo.ChangeEmail(t.Context(), hash, time.Now())
			if tc.dies && !errors.Is(err, ErrInvalidToken) {
				t.Errorf("ChangeEmail after the session ended: %v, want ErrInvalidToken", err)
			}
			if !tc.dies && err != nil {
				t.Errorf("ChangeEmail while its session lives: %v, want the change", err)
			}
		})
	}

	// No session end could take such a link away, so it does not work at all.
	t.Run("stored without a session", func(t *testing.T) {
		repo, db := setup(t)
		userID, _ := createUser(t, db)
		change, hash := newToken(userID, PurposeChangeEmail, "new-"+uuid.NewString()+"@example.com")
		if !createToken(t, repo, change) {
			t.Fatal("change_email token not created")
		}
		if _, err := repo.ChangeEmail(t.Context(), hash, time.Now()); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("ChangeEmail of a link stored before links had a session: %v, want ErrInvalidToken", err)
		}
	})
}

// The cleanup deletes the tokens whose links no longer work, but keeps a used
// token that still counts for the one-link-per-minute rule.
func TestDeleteSpentEmailTokens(t *testing.T) {
	repo, db := setup(t)
	userID, email := createUser(t, db)
	used := at(-time.Second)
	tokens := map[string]*EmailToken{}
	for name, change := range map[string]func(*EmailToken){
		"live":        func(*EmailToken) {},
		"live, old":   func(token *EmailToken) { token.CreatedAt = at(-2 * time.Minute) },
		"expired":     func(token *EmailToken) { token.ExpiresAt = at(-time.Hour) },
		"used, old":   func(token *EmailToken) { token.UsedAt, token.CreatedAt = &used, at(-2*time.Minute) },
		"used, young": func(token *EmailToken) { token.UsedAt = &used },
	} {
		token, _ := newToken(userID, PurposeVerify, email)
		change(token)
		if err := db.Create(token).Error; err != nil {
			t.Fatal(err)
		}
		tokens[name] = token
	}

	n, err := repo.DeleteSpentEmailTokens(t.Context(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if n < 2 {
		t.Errorf("DeleteSpentEmailTokens = %d, want at least this user's 2 spent tokens", n)
	}
	var left []uuid.UUID
	if err := db.Model(&EmailToken{}).Where("user_id = ?", userID).Pluck("id", &left).Error; err != nil {
		t.Fatal(err)
	}
	want := []uuid.UUID{tokens["live"].ID, tokens["live, old"].ID, tokens["used, young"].ID}
	if !sameIDs(left, want) {
		t.Errorf("tokens left = %v, want the two live ones and the young used one %v", left, want)
	}
}
