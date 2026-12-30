package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"template/internal/common"
	"template/internal/common/permission"
	repository "template/internal/modules/user/repository"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type auditEntry struct {
	action        string
	actor, target uuid.UUID
	details       map[string]any
}

// fakeAudit keeps the audit entries in memory.
type fakeAudit struct{ entries []auditEntry }

func (f *fakeAudit) Record(_ context.Context, action string, actor, target uuid.UUID, details map[string]any) {
	f.entries = append(f.entries, auditEntry{action, actor, target, details})
}

// take returns the entries recorded since the last call.
func (f *fakeAudit) take() []auditEntry {
	entries := f.entries
	f.entries = nil
	return entries
}

// auditGroups accepts every group change; noSessions ends no session.
type auditGroups struct{ allowGroups }

func (auditGroups) LeaveAll(context.Context, uuid.UUID) error { return nil }
func (auditGroups) InvalidateTokens(context.Context) error    { return nil }

type noSessions struct{}

func (noSessions) DeleteSessionsByUser(context.Context, uuid.UUID) error { return nil }

func TestAdminChangesAreRecorded(t *testing.T) {
	users, audit := &fakeUsers{}, &fakeAudit{}
	s := New(users, noSessions{}, auditGroups{}, &fakeVerifier{}, audit)
	admin := uuid.New()
	ctx := common.WithUserID(context.Background(), admin)
	var all []auditEntry
	// one fails unless exactly one entry of action by admin on target was recorded,
	// and returns its details.
	one := func(what, action string, target uuid.UUID) map[string]any {
		t.Helper()
		entries := audit.take()
		all = append(all, entries...)
		if len(entries) != 1 || entries[0].action != action || entries[0].actor != admin || entries[0].target != target {
			t.Errorf("%s: recorded %+v, want one %s by the admin on %v", what, entries, action, target)
			return nil
		}
		return entries[0].details
	}

	group := uuid.New()
	user, err := s.Create(ctx, permission.Set{}, "Budi", "budi@example.com", "password-1", []uuid.UUID{group})
	if err != nil {
		t.Fatal(err)
	}
	d := one("create", "user.created", user.ID)
	if d["email"] != "budi@example.com" || !slices.Equal(d["group_ids"].([]uuid.UUID), []uuid.UUID{group}) {
		t.Errorf("create: details %v, want the email and the groups", d)
	}
	if !slices.Equal(users.groups, []uuid.UUID{group}) {
		t.Errorf("create: stored with the groups %v, want %v", users.groups, group)
	}

	if _, err := s.Update(ctx, permission.Set{}, users.stored(), "Budi", "Budi@Example.com", ""); err != nil || len(audit.take()) != 0 {
		t.Errorf("an update that changes nothing (the email only in case): err = %v, want nil and no entry", err)
	}

	if _, err := s.Update(ctx, permission.Set{}, users.stored(), "Budi S.", "budi.s@example.com", ""); err != nil {
		t.Fatal(err)
	}
	d = one("rename and change the email", "user.updated", user.ID)
	if !slices.Equal(d["changed"].([]string), []string{"name", "email"}) || d["old_email"] != "budi@example.com" || d["new_email"] != "budi.s@example.com" {
		t.Errorf("update: details %v, want name and email changed, from budi@ to budi.s@", d)
	}

	if _, err := s.Update(ctx, permission.Set{}, users.stored(), "Budi S.", "budi.s@example.com", "password-2"); err != nil {
		t.Fatal(err)
	}
	if d := one("replace the password", "user.password_set", user.ID); len(d) != 0 {
		t.Errorf("password: details %v, want none", d)
	}

	if err := s.Delete(ctx, permission.Set{}, user.ID); err != nil {
		t.Fatal(err)
	}
	if d := one("delete", "user.deleted", user.ID); d["email"] != "budi.s@example.com" {
		t.Errorf("delete: details %v, want the email", d)
	}

	for _, e := range all {
		raw, _ := json.Marshal(e.details)
		for _, secret := range []string{"password-1", "password-2", "$2a$"} {
			if strings.Contains(string(raw), secret) {
				t.Errorf("%s details %s contain %q", e.action, raw, secret)
			}
		}
	}
}

// noDefaultGroup cannot find the default group.
type noDefaultGroup struct{ auditGroups }

func (noDefaultGroup) NewUserGroups(context.Context, []uuid.UUID) ([]uuid.UUID, error) {
	return nil, errors.New("database is down")
}

// failingCreate cannot store a user (with its groups).
type failingCreate struct{ *fakeUsers }

func (failingCreate) Create(context.Context, *repository.User, []uuid.UUID) error {
	return errors.New("database is down")
}

// A user is stored together with its groups or not at all, and only a stored user
// is recorded. Without groups given, the user joins the default group.
func TestCreationFollowsTheStoredUser(t *testing.T) {
	audit, admin := &fakeAudit{}, uuid.New()
	ctx := common.WithUserID(context.Background(), admin)
	users := &fakeUsers{}
	s := New(users, noSessions{}, auditGroups{}, &fakeVerifier{}, audit)
	if _, err := s.Create(ctx, permission.Set{}, "Budi", "budi@example.com", "password-1", nil); err != nil {
		t.Fatal(err)
	}
	entries := audit.take()
	if !slices.Equal(users.groups, []uuid.UUID{defaultGroup}) || len(entries) != 1 {
		t.Fatalf("Create without groups: stored with %v and recorded %+v, want the default group and one entry", users.groups, entries)
	}
	// The entry names the groups joined, not the request's empty list.
	if got, _ := entries[0].details["group_ids"].([]uuid.UUID); !slices.Equal(got, []uuid.UUID{defaultGroup}) {
		t.Errorf("Create without groups: entry group_ids = %v, want the default group", entries[0].details["group_ids"])
	}

	users = &fakeUsers{}
	s = New(users, noSessions{}, noDefaultGroup{}, &fakeVerifier{}, audit)
	if _, err := s.Create(ctx, permission.Set{}, "Ani", "ani@example.com", "password-1", nil); err == nil || users.user != nil {
		t.Errorf("Create without the default group: err = %v, stored %v; want the error and no user", err, users.user)
	}
	s = New(failingCreate{&fakeUsers{}}, noSessions{}, auditGroups{}, &fakeVerifier{}, audit)
	if _, err := s.Create(ctx, permission.Set{}, "Eko", "eko@example.com", "password-1", nil); err == nil {
		t.Error("Create that cannot store the user: err = nil, want the error")
	}
	if entries := audit.take(); len(entries) != 0 {
		t.Errorf("unstored users recorded %+v, want nothing", entries)
	}
}

// deletedMeanwhile holds a user that another request deletes after this one read
// it: the delete removes no row.
type deletedMeanwhile struct{ *fakeUsers }

func (deletedMeanwhile) Delete(context.Context, *repository.User) error {
	return gorm.ErrRecordNotFound
}

// Of two requests that delete the same user, only the one whose delete removed
// the user records user.deleted; the other is a 404.
func TestDeletionIsRecordedOnce(t *testing.T) {
	audit := &fakeAudit{}
	users := deletedMeanwhile{&fakeUsers{user: &repository.User{Email: "budi@example.com"}}}
	s := New(users, noSessions{}, auditGroups{}, &fakeVerifier{}, audit)

	if err := s.Delete(t.Context(), permission.Set{}, uuid.New()); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("delete of a user deleted meanwhile: err = %v, want gorm.ErrRecordNotFound", err)
	}
	if entries := audit.take(); len(entries) != 0 {
		t.Errorf("delete of a user deleted meanwhile recorded %+v, want nothing", entries)
	}
}
