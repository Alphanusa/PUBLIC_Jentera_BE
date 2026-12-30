package repository

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"template/internal/common"
	"template/internal/common/pgtest"
	"template/internal/common/types"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestNormalizeEmail(t *testing.T) {
	for in, want := range map[string]string{
		"budi@x.com":         "budi@x.com",
		"Budi@X.com":         "budi@x.com",
		"  BUDI@x.com\t":     "budi@x.com",
		"Admin@Example.COM ": "admin@example.com",
	} {
		if got := NormalizeEmail(in); got != want {
			t.Errorf("NormalizeEmail(%q) = %q, want %q", in, got, want)
		}
	}
}

// The tests below run against PostgreSQL (see pgtest). Every user gets a unique
// email.

// newUser returns an unsaved user with a unique email.
func newUser() *User {
	return &User{Email: "user-" + uuid.NewString() + "@example.com", Password: "hash", Name: "Test"}
}

// createUser saves a new user with a unique email.
func createUser(t *testing.T, repo *Repository) *User {
	t.Helper()
	user := newUser()
	if err := repo.Create(t.Context(), user, nil); err != nil {
		t.Fatalf("create user: %v", err)
	}
	return user
}

// An email belongs to one active user, whatever its letter case; a deleted user's
// email can be used again.
func TestEmailIsUniqueAmongActiveUsers(t *testing.T) {
	ctx := t.Context()
	db := pgtest.DB(t)
	repo := New(db)
	email := "budi-" + uuid.NewString() + "@example.com"
	first := &User{Email: "  " + strings.ToUpper(email) + " ", Password: "hash", Name: "Budi"}
	if err := repo.Create(ctx, first, nil); err != nil {
		t.Fatal(err)
	}
	if first.Email != email {
		t.Errorf("stored email %q, want %q", first.Email, email)
	}

	// Each runs in a savepoint (db.Transaction), so the expected error does not
	// abort the test's transaction.
	for name, insert := range map[string]func(tx *gorm.DB) error{
		"Create": func(tx *gorm.DB) error {
			return New(tx).Create(ctx, &User{Email: email, Password: "hash", Name: "Budi"}, nil)
		},
		// The unique index, not only BeforeSave, ignores the letter case.
		"plain SQL in capitals": func(tx *gorm.DB) error {
			return tx.Exec(`INSERT INTO "user".users (email, password, name) VALUES (?, 'hash', 'Budi')`, strings.ToUpper(email)).Error
		},
	} {
		if err := db.Transaction(insert); !errors.Is(err, gorm.ErrDuplicatedKey) {
			t.Errorf("%s with a taken email: %v, want gorm.ErrDuplicatedKey", name, err)
		}
	}

	found, err := repo.FindByEmail(ctx, strings.ToUpper(email))
	if err != nil || found.ID != first.ID {
		t.Fatalf("FindByEmail in capitals = %v, %v; want %s", found, err, first.ID)
	}

	if err := repo.Delete(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.FindByEmail(ctx, email); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("FindByEmail of a deleted user: %v, want gorm.ErrRecordNotFound", err)
	}
	second := &User{Email: email, Password: "hash", Name: "Budi again"}
	if err := repo.Create(ctx, second, nil); err != nil {
		t.Fatalf("Create with a deleted user's email: %v", err)
	}
	if found, err := repo.FindByEmail(ctx, email); err != nil || found.ID != second.ID {
		t.Errorf("FindByEmail = %v, %v; want the new user %s", found, err, second.ID)
	}
}

// Create stores the user and its groups in one transaction: when a group cannot be
// joined, the user is not stored either, so its email stays free and a retry
// succeeds instead of answering 409.
func TestCreateStoresTheUserWithItsGroups(t *testing.T) {
	ctx := t.Context()
	db := pgtest.DB(t)
	repo := New(db)
	var group uuid.UUID
	if err := db.Raw(`INSERT INTO auth.groups (name) VALUES (?) RETURNING id`, "test-"+uuid.NewString()).Row().Scan(&group); err != nil {
		t.Fatal(err)
	}

	user := newUser()
	err := repo.Create(ctx, user, []uuid.UUID{group, uuid.New()}) // the second group does not exist
	if !errors.Is(err, gorm.ErrForeignKeyViolated) {
		t.Fatalf("Create with a group that does not exist: %v, want gorm.ErrForeignKeyViolated", err)
	}
	if _, err := repo.FindByEmail(ctx, user.Email); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("FindByEmail after the failed Create: %v, want gorm.ErrRecordNotFound (no user without its groups)", err)
	}

	// The retry gives the group twice: it is joined once.
	retry := &User{Email: user.Email, Password: "hash", Name: "Test"}
	if err := repo.Create(ctx, retry, []uuid.UUID{group, group}); err != nil {
		t.Fatalf("Create again with the same email, and the group given twice: %v", err)
	}
	var groups []uuid.UUID
	if err := db.Table("auth.user_groups").Where("user_id = ?", retry.ID).Pluck("group_id", &groups).Error; err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(groups, []uuid.UUID{group}) {
		t.Errorf("groups of the new user = %v, want [%v]", groups, group)
	}
}

// Two requests that delete the same user both read it first; only the one whose
// delete removes the row succeeds, so the deletion is recorded once.
func TestDeleteOfADeletedUserIsNotFound(t *testing.T) {
	ctx := t.Context()
	repo := New(pgtest.DB(t))
	user := createUser(t, repo)
	other := *user // read by the other request before the first delete

	if err := repo.Delete(ctx, user); err != nil {
		t.Fatalf("first delete: %v", err)
	}
	if err := repo.Delete(ctx, &other); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("second delete: %v, want gorm.ErrRecordNotFound", err)
	}
}

// UpdateNewEmail saves the user and deletes the links sent to the old address in
// one transaction: when the new address is taken, neither happens.
func TestUpdateNewEmail(t *testing.T) {
	ctx := t.Context()
	db := pgtest.DB(t)
	repo := New(db)
	user, other := createUser(t, repo), createUser(t, repo)
	oldEmail := user.Email
	err := db.Exec(`INSERT INTO auth.email_tokens (user_id, purpose, email, token_hash, expires_at)
		VALUES (?, 'verify', ?, md5(random()::text) || md5(random()::text), now() + interval '1 hour')`, user.ID, user.Email).Error
	if err != nil {
		t.Fatal(err)
	}
	tokens := func() int64 {
		var n int64
		if err := db.Raw(`SELECT count(*) FROM auth.email_tokens WHERE user_id = ?`, user.ID).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}

	user.Email = strings.ToUpper(other.Email)
	if err := repo.UpdateNewEmail(ctx, user, "email"); !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("UpdateNewEmail to another user's email: %v, want gorm.ErrDuplicatedKey", err)
	}
	stored, err := repo.FindByID(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Email != oldEmail || tokens() != 1 {
		t.Errorf("after the clash: email %q with %d tokens, want %q with its token", stored.Email, tokens(), oldEmail)
	}

	user.Email = "new-" + uuid.NewString() + "@example.com"
	if err := repo.UpdateNewEmail(ctx, user, "email"); err != nil {
		t.Fatal(err)
	}
	stored, err = repo.FindByID(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Email != user.Email || tokens() != 0 {
		t.Errorf("after the change: email %q with %d tokens, want %q without tokens", stored.Email, tokens(), user.Email)
	}
}

// Update writes every column it is given, and updated_at with them; GORM would
// skip a misspelled column name without a word, so each column the services use
// is read back here. email_verified_at is also cleared, as an admin's new email does.
func TestUpdateWritesEveryColumnItIsGiven(t *testing.T) {
	ctx := t.Context()
	repo := New(pgtest.DB(t))
	user := createUser(t, repo)
	before, err := repo.FindByID(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}

	verifiedAt := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	changed := *before
	changed.Name, changed.Email, changed.Password, changed.EmailVerifiedAt = "Renamed", "new-"+uuid.NewString()+"@example.com", "new-hash", &verifiedAt
	if err := repo.Update(ctx, &changed, "name", "email", "password", "email_verified_at"); err != nil {
		t.Fatal(err)
	}
	stored, err := repo.FindByID(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Name != changed.Name || stored.Email != changed.Email || stored.Password != changed.Password ||
		stored.EmailVerifiedAt == nil || !stored.EmailVerifiedAt.Equal(verifiedAt) || !stored.UpdatedAt.After(before.UpdatedAt) {
		t.Errorf("stored %+v, want %+v with a later updated_at", stored, changed)
	}

	stored.EmailVerifiedAt = nil
	if err := repo.Update(ctx, stored, "email_verified_at"); err != nil {
		t.Fatal(err)
	}
	if stored, err := repo.FindByID(ctx, user.ID); err != nil || stored.EmailVerifiedAt != nil {
		t.Errorf("after clearing email_verified_at: %+v, %v; want it nil", stored, err)
	}
}

// Without columns, Select would write every field that is not empty, and GORM
// skips a column it does not know: both are refused before anything is written.
func TestUpdateRefusesMissingOrUnknownColumns(t *testing.T) {
	ctx := t.Context()
	repo := New(pgtest.DB(t))
	user := createUser(t, repo)
	stale := *user
	stale.Name, stale.Password = "Renamed", "new-hash"

	for name, update := range map[string]func() error{
		"Update without columns":         func() error { return repo.Update(ctx, &stale) },
		"UpdateNewEmail without columns": func() error { return repo.UpdateNewEmail(ctx, &stale) },
		"a misspelled column":            func() error { return repo.Update(ctx, &stale, "passwrod") },
		"a column not to update":         func() error { return repo.Update(ctx, &stale, "name", "deleted_at") },
	} {
		if err := update(); err == nil || errors.Is(err, gorm.ErrRecordNotFound) {
			t.Errorf("%s: %v, want an error", name, err)
		}
	}
	stored, err := repo.FindByID(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Name != user.Name || stored.Password != user.Password {
		t.Errorf("stored name %q, password %q; want them unchanged", stored.Name, stored.Password)
	}
}

// An update that comes after the user was deleted, such as a rename an admin
// started before another admin deleted the user, finds no row: the user stays
// deleted instead of coming back with its old password.
func TestUpdateDoesNotBringBackADeletedUser(t *testing.T) {
	ctx := t.Context()
	db := pgtest.DB(t)
	repo := New(db)
	user := createUser(t, repo)
	stale, err := repo.FindByID(ctx, user.ID) // read before the delete
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Delete(ctx, user); err != nil {
		t.Fatal(err)
	}

	stale.Name = "Renamed"
	if err := repo.Update(ctx, stale, "name"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("Update of a deleted user: %v, want gorm.ErrRecordNotFound", err)
	}
	stale.Email = "new-" + uuid.NewString() + "@example.com"
	if err := repo.UpdateNewEmail(ctx, stale, "email"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("UpdateNewEmail of a deleted user: %v, want gorm.ErrRecordNotFound", err)
	}
	if found, err := repo.FindByID(ctx, user.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("FindByID after the late updates = %+v, %v; want the user still deleted", found, err)
	}
}

// Changing the password writes only the password: an email change confirmed
// after the user was read keeps its new, verified address.
func TestPasswordChangeKeepsAConfirmedEmail(t *testing.T) {
	ctx := t.Context()
	db := pgtest.DB(t)
	repo := New(db)
	user := createUser(t, repo) // with an unverified email
	// The password change reads the user first.
	stale, err := repo.FindByID(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Meanwhile the user opens an email change link; this is the update the auth
	// module's ChangeEmail makes.
	newEmail := "confirmed-" + uuid.NewString() + "@example.com"
	err = db.Exec(`UPDATE "user".users SET email = ?, email_verified_at = now(), updated_at = now() WHERE id = ?`, newEmail, user.ID).Error
	if err != nil {
		t.Fatal(err)
	}

	stale.Password = "new-hash"
	if err := repo.Update(ctx, stale, "password"); err != nil {
		t.Fatal(err)
	}
	stored, err := repo.FindByID(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Password != "new-hash" || stored.Email != newEmail || stored.EmailVerifiedAt == nil {
		t.Errorf("after the password change: password %q, email %q verified at %v; want new-hash and %q, verified",
			stored.Password, stored.Email, stored.EmailVerifiedAt, newEmail)
	}
}

// The user list (BaseQuery with common.Paginate) leaves out deleted users, pages
// newest first with the id breaking ties, and filters on created_at.
func TestListPagesAndFilters(t *testing.T) {
	ctx := t.Context()
	db := pgtest.DB(t)
	repo := New(db)

	// The users are created on a day long past, which no other user has, so the
	// date filters select this test's users only. Two share a created_at.
	day := time.Date(2001, 2, 3, 0, 0, 0, 0, time.UTC)
	var users []*User
	for _, hour := range []time.Duration{1, 2, 2, 3, 4, 5} {
		user := newUser()
		user.CreatedAt = day.Add(hour * time.Hour)
		if err := repo.Create(ctx, user, nil); err != nil {
			t.Fatal(err)
		}
		users = append(users, user)
	}
	if err := repo.Delete(ctx, users[5]); err != nil {
		t.Fatal(err)
	}
	// Newest first; of the two created at 02:00, the later id (UUIDv7: created
	// later) first.
	want := []uuid.UUID{users[4].ID, users[3].ID, users[2].ID, users[1].ID, users[0].ID}

	var got []uuid.UUID
	for page := 1; page <= 3; page++ {
		q := &types.PaginationQuery{Page: page, Size: 2, FilterDateStart: "2001-02-03", FilterDateEnd: "2001-02-03T23:59:59Z"}
		result, err := common.Paginate[User](ctx, repo.BaseQuery(), q)
		if err != nil {
			t.Fatal(err)
		}
		wantMeta := types.PaginationMeta{TotalCount: 5, TotalPage: 3, Page: page, Count: min(2, 5-2*(page-1))}
		if result.Meta != wantMeta {
			t.Errorf("page %d meta = %+v, want %+v", page, result.Meta, wantMeta)
		}
		for _, user := range result.Items {
			got = append(got, user.ID)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("pages list %v, want %v", got, want)
	}

	// Both bounds are inclusive.
	q := &types.PaginationQuery{FilterDateStart: "2001-02-03T02:00:00Z", FilterDateEnd: "2001-02-03T03:00:00Z"}
	result, err := common.Paginate[User](ctx, repo.BaseQuery(), q)
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, user := range result.Items {
		got = append(got, user.ID)
	}
	if want := []uuid.UUID{users[3].ID, users[2].ID, users[1].ID}; !slices.Equal(got, want) {
		t.Errorf("02:00 to 03:00 lists %v, want %v", got, want)
	}
}
