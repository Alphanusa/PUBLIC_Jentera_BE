package repository

import (
	"bytes"
	"slices"
	"testing"

	"template/internal/common/pgtest"

	"github.com/google/uuid"
)

// These tests run against PostgreSQL (see pgtest). Every test uses categories of
// its own.

// The masters of a category are listed by value, the id breaking ties, so the
// order does not depend on how Postgres happens to read the table. Masters of
// another category and deleted ones are left out.
func TestFindByCategoryListsByValue(t *testing.T) {
	ctx := t.Context()
	repo := New(pgtest.DB(t))
	category, other := MasterCategory("test-"+uuid.NewString()), MasterCategory("test-"+uuid.NewString())
	create := func(category MasterCategory, value string) *Master {
		t.Helper()
		master := &Master{Category: category, Value: value}
		if err := repo.Create(ctx, master); err != nil {
			t.Fatalf("create master: %v", err)
		}
		return master
	}
	c, a1, b, a2 := create(category, "Room C"), create(category, "Room A"), create(category, "Room B"), create(category, "Room A")
	create(other, "Room 0")
	if err := repo.Delete(ctx, create(category, "Room 0")); err != nil {
		t.Fatal(err)
	}
	if bytes.Compare(a1.ID[:], a2.ID[:]) > 0 {
		a1, a2 = a2, a1
	}

	masters, err := repo.FindByCategory(ctx, category)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]uuid.UUID, len(masters))
	for i, m := range masters {
		got[i] = m.ID
	}
	if want := []uuid.UUID{a1.ID, a2.ID, b.ID, c.ID}; !slices.Equal(got, want) {
		t.Errorf("FindByCategory = %v, want %v (Room A, Room A, Room B, Room C)", got, want)
	}
}
