package repository

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// newSession returns an unsaved session of the user that slides until expiresIn
// from now and ends for good absoluteIn from now.
func newSession(userID uuid.UUID, expiresIn, absoluteIn time.Duration) *Session {
	return &Session{UserID: userID, TokenHash: newHash(), ExpiresAt: at(expiresIn), AbsoluteExpiresAt: at(absoluteIn)}
}

// createSessions saves the sessions.
func createSessions(t *testing.T, repo *Repository, sessions ...*Session) {
	t.Helper()
	for _, s := range sessions {
		if err := repo.CreateSession(t.Context(), s); err != nil {
			t.Fatalf("create session: %v", err)
		}
	}
}

// sessionIDs returns the IDs of the user's sessions, whether active or not.
func sessionIDs(t *testing.T, db *gorm.DB, userID uuid.UUID) []uuid.UUID {
	t.Helper()
	var ids []uuid.UUID
	if err := db.Model(&Session{}).Where("user_id = ?", userID).Pluck("id", &ids).Error; err != nil {
		t.Fatal(err)
	}
	return ids
}

// A refresh token rotates once: a second refresh with the same token gets nothing.
func TestRotateSessionOnce(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	userID, _ := createUser(t, db)
	session := newSession(userID, time.Hour, 24*time.Hour)
	createSessions(t, repo, session)
	oldHash, rotatedHash := session.TokenHash, newHash()
	expiresAt := at(2 * time.Hour)

	if ok, err := repo.RotateSession(ctx, session.ID, oldHash, rotatedHash, expiresAt); err != nil || !ok {
		t.Fatalf("first rotation = %v, %v; want true", ok, err)
	}
	if ok, err := repo.RotateSession(ctx, session.ID, oldHash, newHash(), expiresAt); err != nil || ok {
		t.Errorf("second rotation with the old token = %v, %v; want false", ok, err)
	}
	if _, err := repo.FindActiveSessionByTokenHash(ctx, oldHash); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("old token: %v, want gorm.ErrRecordNotFound", err)
	}
	found, err := repo.FindActiveSessionByTokenHash(ctx, rotatedHash)
	if err != nil {
		t.Fatal(err)
	}
	if found.ID != session.ID || !found.ExpiresAt.Equal(expiresAt) {
		t.Errorf("new token finds %s until %v, want %s until %v", found.ID, found.ExpiresAt, session.ID, expiresAt)
	}
}

// A session is active until either of its two expiries; the device list shows
// active sessions only, and DeleteExpiredSessions removes the others, of every
// user.
func TestActiveSessions(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	userID, _ := createUser(t, db)
	otherID, _ := createUser(t, db)
	active := newSession(userID, time.Hour, 24*time.Hour)
	slid := newSession(userID, -time.Minute, 24*time.Hour)    // not refreshed in time
	ended := newSession(userID, time.Hour, -time.Minute)      // past its absolute expiry
	othersOld := newSession(otherID, -time.Minute, time.Hour) // another user's
	createSessions(t, repo, active, slid, ended, othersOld)

	sessions, err := repo.FindActiveSessionsByUser(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].ID != active.ID {
		t.Errorf("FindActiveSessionsByUser = %d sessions, want only %s", len(sessions), active.ID)
	}
	for name, s := range map[string]*Session{"slid": slid, "ended": ended} {
		if _, err := repo.FindActiveSessionByTokenHash(ctx, s.TokenHash); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Errorf("%s session: %v, want gorm.ErrRecordNotFound", name, err)
		}
	}

	n, err := repo.DeleteExpiredSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n < 3 {
		t.Errorf("DeleteExpiredSessions = %d, want at least these users' 3 expired sessions", n)
	}
	if ids := sessionIDs(t, db, userID); !sameIDs(ids, []uuid.UUID{active.ID}) {
		t.Errorf("sessions left = %v, want only %s", ids, active.ID)
	}
	if ids := sessionIDs(t, db, otherID); len(ids) != 0 {
		t.Errorf("the other user's expired session was kept: %v", ids)
	}
}

func TestRevokeSessions(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	userID, _ := createUser(t, db)
	otherID, _ := createUser(t, db)
	phone, laptop, tablet := newSession(userID, time.Hour, 24*time.Hour), newSession(userID, time.Hour, 24*time.Hour), newSession(userID, time.Hour, 24*time.Hour)
	others := newSession(otherID, time.Hour, 24*time.Hour)
	createSessions(t, repo, phone, laptop, tablet, others)

	if err := repo.DeleteUserSession(ctx, others.ID, userID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("revoking another user's session: %v, want gorm.ErrRecordNotFound", err)
	}
	if err := repo.DeleteUserSession(ctx, phone.ID, userID); err != nil {
		t.Fatal(err)
	}
	if ids := sessionIDs(t, db, userID); !sameIDs(ids, []uuid.UUID{laptop.ID, tablet.ID}) {
		t.Errorf("after revoking one: %v, want the laptop and the tablet", ids)
	}

	if err := repo.DeleteSessionsByUser(ctx, userID); err != nil {
		t.Fatal(err)
	}
	if ids := sessionIDs(t, db, userID); len(ids) != 0 {
		t.Errorf("after revoking all: %v, want none", ids)
	}
	if ids := sessionIDs(t, db, otherID); !sameIDs(ids, []uuid.UUID{others.ID}) {
		t.Errorf("the other user's sessions = %v, want %s kept", ids, others.ID)
	}
}

// Logout deletes the session of a refresh token and returns it, so the audit log
// can name its user; an unknown token deletes nothing and returns nil.
func TestDeleteSessionByTokenHash(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	userID, _ := createUser(t, db)
	session, kept := newSession(userID, time.Hour, 24*time.Hour), newSession(userID, time.Hour, 24*time.Hour)
	createSessions(t, repo, session, kept)

	deleted, err := repo.DeleteSessionByTokenHash(ctx, session.TokenHash)
	if err != nil {
		t.Fatal(err)
	}
	if deleted == nil || deleted.ID != session.ID || deleted.UserID != userID {
		t.Errorf("DeleteSessionByTokenHash = %+v, want session %s of user %s", deleted, session.ID, userID)
	}
	if ids := sessionIDs(t, db, userID); !sameIDs(ids, []uuid.UUID{kept.ID}) {
		t.Errorf("sessions left = %v, want only %s", ids, kept.ID)
	}

	if deleted, err := repo.DeleteSessionByTokenHash(ctx, newHash()); err != nil || deleted != nil {
		t.Errorf("an unknown token: %+v, %v; want nil, nil", deleted, err)
	}
	if deleted, err := repo.DeleteSessionByTokenHash(ctx, session.TokenHash); err != nil || deleted != nil {
		t.Errorf("the same token again: %+v, %v; want nil, nil", deleted, err)
	}
}

// SudoUntil reads the confirmation of an active session of the user only: an
// ended, expired, or other user's session, or one without sudo, has none.
func TestSudoUntil(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	userID, _ := createUser(t, db)
	otherID, _ := createUser(t, db)
	active, plain, expired := newSession(userID, time.Hour, 24*time.Hour), newSession(userID, time.Hour, 24*time.Hour), newSession(userID, -time.Minute, 24*time.Hour)
	createSessions(t, repo, active, plain, expired)
	until := at(10 * time.Minute)
	if err := db.Model(&Session{}).Where("id IN ?", []uuid.UUID{active.ID, expired.ID}).Update("sudo_until", until).Error; err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		id, userID uuid.UUID
		want       time.Time
	}{
		"the active session":          {active.ID, userID, until},
		"a session without sudo":      {plain.ID, userID, time.Time{}},
		"an expired session":          {expired.ID, userID, time.Time{}},
		"the session of another user": {active.ID, otherID, time.Time{}},
	} {
		got, err := repo.SudoUntil(ctx, tc.id, tc.userID)
		if err != nil || !got.Equal(tc.want) {
			t.Errorf("%s: SudoUntil = %v, %v; want %v", name, got, err, tc.want)
		}
	}
	if err := repo.DeleteUserSession(ctx, active.ID, userID); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.SudoUntil(ctx, active.ID, userID); err != nil || !got.IsZero() {
		t.Errorf("an ended session: SudoUntil = %v, %v; want the zero time", got, err)
	}
}
