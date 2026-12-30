package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"template/internal/common"
	authrepo "template/internal/modules/auth/repository"
	userrepo "template/internal/modules/user/repository"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type auditEntry struct {
	action        string
	actor, target uuid.UUID
	details       map[string]any
}

// fakeAudit keeps the audit entries in memory; parallel logins record at once.
type fakeAudit struct {
	mu      sync.Mutex
	entries []auditEntry
}

func (f *fakeAudit) Record(_ context.Context, action string, actor, target uuid.UUID, details map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries = append(f.entries, auditEntry{action, actor, target, details})
}

// take returns the entries recorded since the last call.
func (f *fakeAudit) take() []auditEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	entries := f.entries
	f.entries = nil
	return entries
}

func auditOf(s *Service) *fakeAudit { return s.audit.(*fakeAudit) }

// wantEntry fails unless entries is exactly one entry of action by actor on
// target whose details hold want (and maybe more), and returns that entry.
func wantEntry(t *testing.T, what string, entries []auditEntry, action string, actor, target uuid.UUID, want map[string]any) auditEntry {
	t.Helper()
	if len(entries) != 1 {
		t.Errorf("%s: recorded %+v, want one %s", what, entries, action)
		return auditEntry{}
	}
	e := entries[0]
	if e.action != action || e.actor != actor || e.target != target {
		t.Errorf("%s: recorded %s by %v on %v, want %s by %v on %v", what, e.action, e.actor, e.target, action, actor, target)
	}
	for k, v := range want {
		if e.details[k] != v {
			t.Errorf("%s: details[%q] = %v, want %v (details %v)", what, k, e.details[k], v, e.details)
		}
	}
	return e
}

// noSecrets fails when one of the secrets shows up in the details of an entry.
func noSecrets(t *testing.T, entries []auditEntry, secrets ...string) {
	t.Helper()
	for _, e := range entries {
		raw, err := json.Marshal(e.details)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range secrets {
			if strings.Contains(string(raw), secret) {
				t.Errorf("%s details %s contain the secret %q", e.action, raw, secret)
			}
		}
	}
}

func TestLoginIsRecorded(t *testing.T) {
	s, users, _ := newLockoutService(t)
	audit, budi := auditOf(s), users.user.ID
	ctx := context.Background()
	var all []auditEntry
	take := func() []auditEntry { e := audit.take(); all = append(all, e...); return e }

	_, _, _ = s.Login(ctx, "Nobody@Example.com", "guess-1", "", "", "")
	wantEntry(t, "unknown email", take(), "auth.login_failed", uuid.Nil, uuid.Nil, map[string]any{"email": "nobody@example.com", "reason": "unknown_email"})

	_, _, _ = s.Login(ctx, "budi@example.com", "guess-2", "", "", "")
	wantEntry(t, "wrong password", take(), "auth.login_failed", budi, budi, map[string]any{"email": "budi@example.com", "reason": "wrong_password"})

	_, refresh, err := s.Login(ctx, "budi@example.com", lockoutPassword, "laptop", "", "")
	if err != nil {
		t.Fatal(err)
	}
	e := wantEntry(t, "right password", take(), "auth.login", budi, budi, nil)
	if id, ok := e.details["session_id"].(uuid.UUID); !ok || id == uuid.Nil {
		t.Errorf("login details %v, want the session_id", e.details)
	}

	users.user.EmailVerifiedAt = nil
	_, _, _ = s.Login(ctx, "budi@example.com", lockoutPassword, "", "", "")
	wantEntry(t, "unverified", take(), "auth.login_failed", budi, budi, map[string]any{"reason": "email_not_verified"})

	for range lockoutMaxFailures {
		_, _, _ = s.Login(ctx, "budi@example.com", "guess-3", "", "", "")
	}
	take()
	_, _, err = s.Login(ctx, "budi@example.com", lockoutPassword, "", "", "")
	if lockedFor(err) == 0 {
		t.Fatalf("err = %v, want a lock", err)
	}
	// A locked attempt does not look the account up, so it names no user.
	wantEntry(t, "locked", take(), "auth.login_locked", uuid.Nil, uuid.Nil, map[string]any{"email": "budi@example.com"})

	noSecrets(t, all, lockoutPassword, "guess-1", "guess-2", "guess-3", refresh, hashRefreshToken(refresh))
}

// auditSessions ends sessions: the session of a refresh token known is its
// owner's; DeleteUserSession finds only known.
type auditSessions struct {
	lockoutSessions
	owner, known uuid.UUID
}

func (a auditSessions) DeleteSessionByTokenHash(_ context.Context, tokenHash string) (*authrepo.Session, error) {
	if tokenHash != hashRefreshToken("known-token") {
		return nil, nil
	}
	return &authrepo.Session{ID: a.known, UserID: a.owner}, nil
}

func (a auditSessions) DeleteUserSession(_ context.Context, id, userID uuid.UUID) error {
	if id != a.known || userID != a.owner {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (auditSessions) DeleteSessionsByUser(context.Context, uuid.UUID) error { return nil }

func TestSudoAndPasswordChangesAreRecorded(t *testing.T) {
	s, users, _ := newLockoutService(t)
	audit, budi, session := auditOf(s), users.user.ID, uuid.New()
	s.sessions = auditSessions{owner: budi}
	ctx := context.Background()
	var all []auditEntry
	take := func() []auditEntry { e := audit.take(); all = append(all, e...); return e }

	_, _, _ = s.Sudo(ctx, budi, session, "guess-1")
	wantEntry(t, "sudo, wrong password", take(), "auth.sudo_failed", budi, budi, map[string]any{"session_id": session})
	if _, _, err := s.Sudo(ctx, budi, session, lockoutPassword); err != nil {
		t.Fatal(err)
	}
	wantEntry(t, "sudo", take(), "auth.sudo", budi, budi, map[string]any{"session_id": session})

	// A wrong old password counts against the sudo lock, so it is recorded as such.
	_ = s.ChangePassword(ctx, budi, "guess-2", "new-password-1", false)
	wantEntry(t, "change password, wrong old password", take(), "auth.sudo_failed", budi, budi, map[string]any{"via": "change_password"})
	if err := s.ChangePassword(ctx, budi, lockoutPassword, "new-password-1", true); err != nil {
		t.Fatal(err)
	}
	wantEntry(t, "change password", take(), "auth.password_changed", budi, budi, map[string]any{"logout_all": true})

	for range lockoutMaxFailures {
		_, _, _ = s.Sudo(ctx, budi, session, "guess-3")
	}
	take()
	_, _, _ = s.Sudo(ctx, budi, session, "new-password-1")
	wantEntry(t, "sudo, locked", take(), "auth.sudo_locked", budi, budi, map[string]any{"session_id": session})
	_ = s.ChangePassword(ctx, budi, "new-password-1", "new-password-2", false)
	wantEntry(t, "change password, locked", take(), "auth.sudo_locked", budi, budi, map[string]any{"via": "change_password"})

	noSecrets(t, all, lockoutPassword, "guess-1", "guess-2", "guess-3", "new-password-1", "new-password-2")
}

func TestEndedSessionsAreRecorded(t *testing.T) {
	s, users, _ := newLockoutService(t)
	audit, budi, device := auditOf(s), users.user.ID, uuid.New()
	s.sessions = auditSessions{owner: budi, known: device}
	ctx := context.Background()

	if err := s.Logout(ctx, "known-token"); err != nil {
		t.Fatal(err)
	}
	all := audit.take()
	wantEntry(t, "logout", all, "auth.logout", budi, budi, map[string]any{"session_id": device})
	noSecrets(t, all, "known-token", hashRefreshToken("known-token"))
	if err := s.Logout(ctx, "unknown-token"); err != nil || len(audit.take()) != 0 {
		t.Errorf("logout with an unknown token: err = %v, want nil and no entry", err)
	}

	if err := s.RevokeDevice(ctx, budi, device); err != nil {
		t.Fatal(err)
	}
	wantEntry(t, "revoke a device", audit.take(), "auth.device_revoked", budi, budi, map[string]any{"session_id": device})
	if err := s.RevokeDevice(ctx, budi, uuid.New()); !errors.Is(err, gorm.ErrRecordNotFound) || len(audit.take()) != 0 {
		t.Errorf("revoke an unknown device: err = %v, want not found and no entry", err)
	}

	if err := s.LogoutAll(ctx, budi); err != nil {
		t.Fatal(err)
	}
	wantEntry(t, "logout all", audit.take(), "auth.logout_all", budi, budi, nil)
}

func TestEmailLinksAreRecorded(t *testing.T) {
	budi := &userrepo.User{BaseModel: common.BaseModel{ID: uuid.New()}, Email: "budi@example.com"}
	s, tokens, _ := newEmailService(budi)
	audit, owner := auditOf(s), tokens.user
	ctx := context.Background()

	var all []auditEntry
	take := func() []auditEntry { e := audit.take(); all = append(all, e...); return e }

	if err := s.VerifyEmail(ctx, "verify-token"); err != nil {
		t.Fatal(err)
	}
	wantEntry(t, "verify email", take(), "auth.email_verified", owner, owner, nil)
	if err := s.ResetPassword(ctx, "reset-token", "new-password-1"); err != nil {
		t.Fatal(err)
	}
	wantEntry(t, "reset password", take(), "auth.password_reset", owner, owner, nil)
	if err := s.ConfirmEmail(ctx, "confirm-token"); err != nil {
		t.Fatal(err)
	}
	wantEntry(t, "confirm email", take(), "auth.email_changed", owner, owner,
		map[string]any{"old_email": "old@example.com", "new_email": "new@example.com"})

	if _, err := s.ChangeEmail(ctx, budi.ID, uuid.New(), "Budi.S@Example.com"); err != nil {
		t.Fatal(err)
	}
	wantEntry(t, "change email", take(), "auth.email_change_requested", budi.ID, budi.ID,
		map[string]any{"old_email": "budi@example.com", "new_email": "budi.s@example.com"})
	// The link of the change is made in the background, after the entry; the
	// entries can hold no part of it, nor of the tokens and the password above.
	noSecrets(t, all, "new-password-1", hashRefreshToken("verify-token"), hashRefreshToken("reset-token"), hashRefreshToken("confirm-token"))
}

func TestWithoutEmailRegisterAndEmailChangeAreRecorded(t *testing.T) {
	s, users, _, _ := newNoMailService(t)
	audit, budi := auditOf(s), users.user.ID

	if _, err := s.ChangeEmail(t.Context(), budi, uuid.New(), "Budi.S@Example.com"); err != nil {
		t.Fatal(err)
	}
	wantEntry(t, "change email without email", audit.take(), "auth.email_changed", budi, budi,
		map[string]any{"old_email": "budi@example.com", "new_email": "budi.s@example.com"})

	if err := s.Register(t.Context(), "ani@example.com", "password123", "Ani"); err != nil {
		t.Fatal(err)
	}
	ani := users.user.ID
	all := audit.take()
	wantEntry(t, "register", all, "auth.register", ani, ani, map[string]any{"email": "ani@example.com"})
	noSecrets(t, all, "password123", users.user.Password)
}

func TestUnlockIsRecordedWithTheCaller(t *testing.T) {
	s, users, _ := newLockoutService(t)
	admin := uuid.New()
	ctx := common.WithUserID(context.Background(), admin)

	if err := s.Unlock(ctx, root, users.user.ID); err != nil {
		t.Fatal(err)
	}
	wantEntry(t, "unlock", auditOf(s).take(), "auth.unlocked", admin, users.user.ID, nil)

	if err := s.Unlock(ctx, root, uuid.New()); err == nil || len(auditOf(s).take()) != 0 {
		t.Errorf("unlock an unknown user: err = %v, want an error and no entry", err)
	}
}

func TestPermissionChangesAreRecorded(t *testing.T) {
	repo, ids := newFakeRepo("editors", "leads")
	p := newTestPermissions(repo)
	audit, editors := p.audit.(*fakeAudit), ids["editors"]
	admin, user := uuid.New(), uuid.New()
	ctx := common.WithUserID(context.Background(), admin)
	tomorrow := time.Now().Add(24 * time.Hour)

	created, err := p.CreateGroup(ctx, "writers", "")
	if err != nil {
		t.Fatal(err)
	}
	wantEntry(t, "create a group", audit.take(), "auth.group_created", admin, uuid.Nil, map[string]any{"group_id": created.ID, "name": "writers"})

	if _, err := p.UpdateGroup(ctx, editors, "editors", ""); err != nil || len(audit.take()) != 0 {
		t.Errorf("an update that changes nothing: err = %v, want nil and no entry", err)
	}
	if _, err := p.UpdateGroup(ctx, editors, "authors", "Write notes"); err != nil {
		t.Fatal(err)
	}
	e := wantEntry(t, "rename a group", audit.take(), "auth.group_updated", admin, uuid.Nil,
		map[string]any{"group_id": editors, "name": "authors", "old_name": "editors"})
	if changed, _ := e.details["changed"].([]string); !slices.Equal(changed, []string{"name", "description"}) {
		t.Errorf("changed = %v, want [name description]", e.details["changed"])
	}

	nodes := []authrepo.NodeValue{{Node: "note.*", Value: true}, {Node: "note.note.delete", Value: false}}
	if _, err := p.SetGroupPermissions(ctx, root, editors, nodes); err != nil {
		t.Fatal(err)
	}
	e = wantEntry(t, "set a group's nodes", audit.take(), "auth.group_nodes_set", admin, uuid.Nil, map[string]any{"group_id": editors})
	if got, _ := e.details["permissions"].([]authrepo.NodeValue); !slices.Equal(got, nodes) {
		t.Errorf("permissions = %v, want %v", e.details["permissions"], nodes)
	}

	if _, err := p.SetGroupParents(ctx, root, editors, []uuid.UUID{ids["leads"]}); err != nil {
		t.Fatal(err)
	}
	e = wantEntry(t, "set a group's parents", audit.take(), "auth.group_parents_set", admin, uuid.Nil, map[string]any{"group_id": editors})
	if got, _ := e.details["parent_ids"].([]uuid.UUID); !slices.Equal(got, []uuid.UUID{ids["leads"]}) {
		t.Errorf("parent_ids = %v, want the leads group", e.details["parent_ids"])
	}

	if _, err := p.SetUserGroups(ctx, root, user, []authrepo.Membership{{GroupID: editors, ExpiresAt: &tomorrow}}); err != nil {
		t.Fatal(err)
	}
	e = wantEntry(t, "set a user's groups", audit.take(), "auth.user_groups_set", admin, user, nil)
	if groups, _ := e.details["groups"].([]map[string]any); len(groups) != 1 || groups[0]["group_id"] != editors || groups[0]["expires_at"] != &tomorrow {
		t.Errorf("groups = %v, want editors until tomorrow", e.details["groups"])
	}

	userNodes := []authrepo.UserNode{userNode("note.note.read", true, &tomorrow)}
	if _, err := p.SetUserPermissions(ctx, root, user, userNodes); err != nil {
		t.Fatal(err)
	}
	e = wantEntry(t, "set a user's nodes", audit.take(), "auth.user_nodes_set", admin, user, nil)
	if got, _ := e.details["permissions"].([]authrepo.UserNode); len(got) != 1 || got[0].Node != "note.note.read" || got[0].ExpiresAt != &tomorrow {
		t.Errorf("permissions = %v, want note.note.read until tomorrow", e.details["permissions"])
	}

	if err := p.DeleteGroup(ctx, root, ids["leads"]); err != nil {
		t.Fatal(err)
	}
	wantEntry(t, "delete a group", audit.take(), "auth.group_deleted", admin, uuid.Nil, map[string]any{"group_id": ids["leads"], "name": "leads"})

	// A change the repository refuses is not recorded.
	repo.err = authrepo.ErrStale
	if _, err := p.SetUserGroups(ctx, root, user, nil); err == nil || len(audit.take()) != 0 {
		t.Errorf("a refused change: err = %v, want an error and no entry", err)
	}
}

// failingVersion cannot read the permission version, so no access token can be
// made.
type failingVersion struct{ *fakeRepo }

func (failingVersion) PermissionVersion(context.Context) (int64, error) {
	return 0, errors.New("database is down")
}

// failingSessions can neither store a session nor start sudo on one.
type failingSessions struct{ lockoutSessions }

func (failingSessions) CreateSession(context.Context, *authrepo.Session) error {
	return errors.New("database is down")
}

func (failingSessions) StartSudo(context.Context, uuid.UUID, uuid.UUID, time.Time) (bool, error) {
	return false, errors.New("database is down")
}

// failingCreate cannot store a user.
type failingCreate struct{ *lockoutUsers }

func (failingCreate) Create(context.Context, *userrepo.User, []uuid.UUID) error {
	return errors.New("database is down")
}

// An entry follows the stored change: a step that fails after it (the token of a
// login or sudo) does not undo the entry, and a change that is not stored (also a
// new user whose default group cannot be found) leaves none.
func TestEntriesFollowTheStoredChange(t *testing.T) {
	s, users, _ := newLockoutService(t)
	audit, budi, session := auditOf(s), users.user.ID, uuid.New()
	s.perms.repo = failingVersion{s.perms.repo.(*fakeRepo)}

	if _, _, err := s.Login(t.Context(), "budi@example.com", lockoutPassword, "", "", ""); err == nil {
		t.Error("login without an access token: err = nil, want the error")
	}
	e := wantEntry(t, "login whose token fails", audit.take(), "auth.login", budi, budi, nil)
	if id, ok := e.details["session_id"].(uuid.UUID); !ok || id == uuid.Nil {
		t.Errorf("login details %v, want the stored session", e.details)
	}
	if _, _, err := s.Sudo(t.Context(), budi, session, lockoutPassword); err == nil {
		t.Error("sudo without an access token: err = nil, want the error")
	}
	wantEntry(t, "sudo whose token fails", audit.take(), "auth.sudo", budi, budi, map[string]any{"session_id": session})
	// The fake has no default group to join: the user is not stored.
	if err := s.Register(t.Context(), "ani@example.com", "password123", "Ani"); err == nil || users.user.ID != budi {
		t.Errorf("register without the default group: err = %v, stored %s; want the error and no new user", err, users.user.Email)
	}
	if entries := audit.take(); len(entries) != 0 {
		t.Errorf("register without the default group recorded %+v, want nothing", entries)
	}

	s, users, _ = newLockoutService(t)
	audit, budi = auditOf(s), users.user.ID
	s.sessions, s.users = failingSessions{}, failingCreate{users}
	_, _, loginErr := s.Login(t.Context(), "budi@example.com", lockoutPassword, "", "", "")
	_, _, sudoErr := s.Sudo(t.Context(), budi, session, lockoutPassword)
	registerErr := s.Register(t.Context(), "eko@example.com", "password123", "Eko")
	if loginErr == nil || sudoErr == nil || registerErr == nil {
		t.Errorf("unstored changes: login %v, sudo %v, register %v; want three errors", loginErr, sudoErr, registerErr)
	}
	if entries := audit.take(); len(entries) != 0 {
		t.Errorf("unstored changes recorded %+v, want nothing", entries)
	}
}
