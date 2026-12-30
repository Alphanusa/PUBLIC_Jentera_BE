package repository

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"template/internal/common/pgtest"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Helpers of the tests that run against PostgreSQL (see pgtest). Every test makes
// its own users and groups, with unique emails and names.

// setup returns a Repository on the test's transaction, and the transaction.
func setup(t *testing.T) (*Repository, *gorm.DB) {
	db := pgtest.DB(t)
	return New(db), db
}

// createUser inserts an active user with an unverified, unique email.
func createUser(t *testing.T, db *gorm.DB) (uuid.UUID, string) {
	t.Helper()
	id, email := uuid.New(), "user-"+uuid.NewString()+"@example.com"
	err := db.Exec(`INSERT INTO "user".users (id, email, password, name) VALUES (?, ?, '', 'Test')`, id, email).Error
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return id, email
}

// createGroup saves a group with a unique name and the given nodes.
func createGroup(t *testing.T, repo *Repository, nodes ...NodeValue) *Group {
	t.Helper()
	group := &Group{Name: "test-" + uuid.NewString()}
	if err := repo.CreateGroup(t.Context(), group); err != nil {
		t.Fatalf("create group: %v", err)
	}
	if err := repo.SetGroupPermissions(t.Context(), group.ID, nil, nodes); err != nil {
		t.Fatalf("set group nodes: %v", err)
	}
	return group
}

// newHash returns a random token hash, as stored for refresh and email tokens.
func newHash() string {
	sum := sha256.Sum256([]byte(uuid.NewString()))
	return hex.EncodeToString(sum[:])
}

// at returns now plus d, truncated to the microseconds Postgres keeps, so a time
// read back compares equal.
func at(d time.Duration) time.Time {
	return time.Now().Add(d).Truncate(time.Microsecond)
}
