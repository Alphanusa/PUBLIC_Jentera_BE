package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"template/internal/common/permission"
	repository "template/internal/modules/user/repository"

	"github.com/google/uuid"
)

// fakeUsers keeps one user in memory, the groups it was created with, the columns
// of the last update, and counts the reads and the saves that dropped the user's
// email links. Like the model's BeforeSave hook, it stores emails normalized.
// Methods a test does not need fall through to the nil embedded interface and panic.
type fakeUsers struct {
	Repository
	user         *repository.User
	groups       []uuid.UUID
	columns      []string
	reads        int
	linksDropped int
}

func (f *fakeUsers) Create(_ context.Context, user *repository.User, groupIDs []uuid.UUID) error {
	user.ID = uuid.New()
	user.Email = repository.NormalizeEmail(user.Email)
	f.user, f.groups = user, groupIDs
	return nil
}

func (f *fakeUsers) FindByID(context.Context, uuid.UUID) (*repository.User, error) {
	f.reads++
	return f.stored(), nil
}

// stored returns a copy of the user, as the controller reads it before Update.
func (f *fakeUsers) stored() *repository.User {
	copy := *f.user
	return &copy
}

func (f *fakeUsers) Update(_ context.Context, user *repository.User, columns ...string) error {
	user.Email = repository.NormalizeEmail(user.Email)
	f.user, f.columns = user, columns
	return nil
}

func (f *fakeUsers) UpdateNewEmail(ctx context.Context, user *repository.User, columns ...string) error {
	f.linksDropped++
	return f.Update(ctx, user, columns...)
}

func (f *fakeUsers) Delete(context.Context, *repository.User) error {
	f.user = nil
	return nil
}

// defaultGroup is the default group of allowGroups.
var defaultGroup = uuid.New()

// allowGroups accepts every group check.
type allowGroups struct{ Groups }

func (allowGroups) CheckGroups(context.Context, []uuid.UUID) error               { return nil }
func (allowGroups) CanAssign(context.Context, permission.Set, []uuid.UUID) error { return nil }
func (allowGroups) CanManage(context.Context, permission.Set, uuid.UUID) error   { return nil }

func (allowGroups) NewUserGroups(_ context.Context, groupIDs []uuid.UUID) ([]uuid.UUID, error) {
	if len(groupIDs) == 0 {
		return []uuid.UUID{defaultGroup}, nil
	}
	return groupIDs, nil
}

// fakeVerifier records the addresses it sends links to. With noMail it stands
// for MAIL_PROVIDER=none.
type fakeVerifier struct {
	sentTo []string
	noMail bool
}

func (f *fakeVerifier) SendsEmail() bool { return !f.noMail }

func (f *fakeVerifier) SendVerification(_ context.Context, user *repository.User) {
	f.sentTo = append(f.sentTo, user.Email)
}

func TestCreateSendsVerification(t *testing.T) {
	users, verifier := &fakeUsers{}, &fakeVerifier{}
	s := New(users, nil, allowGroups{}, verifier, &fakeAudit{})

	user, err := s.Create(t.Context(), permission.Set{}, "Budi", "budi@example.com", "password123", nil)
	if err != nil {
		t.Fatal(err)
	}
	if user.EmailVerifiedAt != nil || len(verifier.sentTo) != 1 || verifier.sentTo[0] != "budi@example.com" {
		t.Errorf("verified at %v, links sent to %v; want unverified and one link to budi@example.com", user.EmailVerifiedAt, verifier.sentTo)
	}
}

func TestUpdateResetsVerificationOnlyWhenTheEmailChanges(t *testing.T) {
	verifiedAt := time.Now()
	users := &fakeUsers{user: &repository.User{Email: "budi@example.com", Name: "Budi", EmailVerifiedAt: &verifiedAt}}
	verifier := &fakeVerifier{}
	s := New(users, nil, allowGroups{}, verifier, &fakeAudit{})

	user, err := s.Update(t.Context(), permission.Set{}, users.stored(), "Budi S.", "Budi@Example.com", "")
	if err != nil {
		t.Fatal(err)
	}
	if user.EmailVerifiedAt == nil || len(verifier.sentTo) != 0 || users.linksDropped != 0 {
		t.Errorf("rename with the same email (other case): verified at %v, links sent to %v; want still verified and no link", user.EmailVerifiedAt, verifier.sentTo)
	}

	user, err = s.Update(t.Context(), permission.Set{}, users.stored(), "Budi S.", "budi.s@example.com", "")
	if err != nil {
		t.Fatal(err)
	}
	if user.EmailVerifiedAt != nil || users.user.EmailVerifiedAt != nil || len(verifier.sentTo) != 1 || verifier.sentTo[0] != "budi.s@example.com" {
		t.Errorf("new email: verified at %v (stored %v), links sent to %v; want unverified and one link to the new address",
			user.EmailVerifiedAt, users.user.EmailVerifiedAt, verifier.sentTo)
	}
	if users.linksDropped != 1 {
		t.Errorf("new email saved %d times with UpdateNewEmail, want once, so the old links are dropped", users.linksDropped)
	}
}

func TestWithoutEmailAddressesAreVerifiedAtOnce(t *testing.T) {
	users, verifier := &fakeUsers{}, &fakeVerifier{noMail: true}
	s := New(users, nil, allowGroups{}, verifier, &fakeAudit{})

	user, err := s.Create(t.Context(), permission.Set{}, "Budi", "budi@example.com", "password123", nil)
	if err != nil {
		t.Fatal(err)
	}
	if user.EmailVerifiedAt == nil || users.user.EmailVerifiedAt == nil {
		t.Fatalf("created without email: verified at %v (stored %v), want verified at once", user.EmailVerifiedAt, users.user.EmailVerifiedAt)
	}

	user, err = s.Update(t.Context(), permission.Set{}, users.stored(), "Budi", "budi.s@example.com", "")
	if err != nil {
		t.Fatal(err)
	}
	if user.Email != "budi.s@example.com" || user.EmailVerifiedAt == nil || users.user.EmailVerifiedAt == nil {
		t.Errorf("new email without email: %q verified at %v (stored %v), want still verified", user.Email, user.EmailVerifiedAt, users.user.EmailVerifiedAt)
	}
	if users.linksDropped != 1 || len(verifier.sentTo) != 0 {
		t.Errorf("saved with UpdateNewEmail %d times and sent links to %v; want once and none", users.linksDropped, verifier.sentTo)
	}
}

// The controller reads the user to decide whether the change needs sudo and hands
// it to Update, so a PUT reads the user once.
func TestUpdateDoesNotReadTheUserAgain(t *testing.T) {
	users := &fakeUsers{user: &repository.User{Email: "budi@example.com", Name: "Budi"}}
	s := New(users, noSessions{}, auditGroups{}, &fakeVerifier{}, &fakeAudit{})

	user, err := s.Update(t.Context(), permission.Set{}, users.stored(), "Budi S.", "budi.s@example.com", "password-2")
	if err != nil {
		t.Fatal(err)
	}
	if users.reads != 0 || user.Name != "Budi S." || users.user.Email != "budi.s@example.com" {
		t.Errorf("Update read the user %d times and stored %q <%s>, want no read and the new name and email", users.reads, users.user.Name, users.user.Email)
	}
}

// Update writes only the columns the request changes, so it does not undo a change
// made since the user was read, such as a new password the user set meanwhile.
func TestUpdateWritesOnlyTheChangedColumns(t *testing.T) {
	verifiedAt := time.Now()
	users := &fakeUsers{user: &repository.User{Email: "budi@example.com", Name: "Budi", EmailVerifiedAt: &verifiedAt}}
	s := New(users, noSessions{}, auditGroups{}, &fakeVerifier{}, &fakeAudit{})

	for _, tc := range []struct {
		name, email, password string
		want                  []string
	}{
		{"Budi S.", "Budi@Example.com", "", []string{"name"}}, // the email only in case
		{"Budi S.", "budi.s@example.com", "", []string{"name", "email", "email_verified_at"}},
		{"Budi S.", "budi.s@example.com", "password-2", []string{"name", "password"}},
	} {
		if _, err := s.Update(t.Context(), permission.Set{}, users.stored(), tc.name, tc.email, tc.password); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(users.columns, tc.want) {
			t.Errorf("Update(%q, %q, password set: %v) wrote %v, want %v", tc.name, tc.email, tc.password != "", users.columns, tc.want)
		}
	}
}
