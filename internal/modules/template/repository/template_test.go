package repository

import (
	"errors"
	"testing"

	"template/internal/common/pgtest"

	"gorm.io/gorm"
)

// TestCRUD runs the repository against PostgreSQL in a transaction that is rolled
// back at the end (see pgtest); without TEST_DATABASE_URL it is skipped. Give
// each query the module adds a test like this one.
func TestCRUD(t *testing.T) {
	ctx := t.Context()
	repo := New(pgtest.DB(t))
	count := func(id any) int64 {
		var n int64
		if err := repo.BaseQuery().Where("id = ?", id).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}

	created := &Template{Value: "first"}
	if err := repo.Create(ctx, created); err != nil {
		t.Fatal(err)
	}
	found, err := repo.FindByID(ctx, created.ID)
	if err != nil || found.Value != "first" {
		t.Fatalf("FindByID = %+v, %v; want value first", found, err)
	}

	found.Value = "second"
	if err := repo.Update(ctx, found); err != nil {
		t.Fatal(err)
	}
	if found, err := repo.FindByID(ctx, created.ID); err != nil || found.Value != "second" {
		t.Errorf("after Update = %+v, %v; want value second", found, err)
	}
	if n := count(created.ID); n != 1 {
		t.Errorf("BaseQuery lists it %d times, want once", n)
	}

	// Delete is a soft delete: the row stays, with deleted_at set, and queries
	// leave it out.
	stale := *found // read by a request that updates it after the delete
	if err := repo.Delete(ctx, found); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.FindByID(ctx, created.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("FindByID after Delete: %v, want gorm.ErrRecordNotFound", err)
	}
	// An update that comes after the delete finds no row and does not bring it back.
	stale.Value = "too late"
	if err := repo.Update(ctx, &stale); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("Update after Delete: %v, want gorm.ErrRecordNotFound", err)
	}
	if _, err := repo.FindByID(ctx, created.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("FindByID after a late Update: %v, want the template still deleted", err)
	}
	if n := count(created.ID); n != 0 {
		t.Errorf("BaseQuery lists it %d times after Delete, want none", n)
	}
	var deleted int64
	if err := repo.BaseQuery().Unscoped().Where("id = ? AND deleted_at IS NOT NULL", created.ID).Count(&deleted).Error; err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Errorf("%d deleted rows, want the row kept with deleted_at set", deleted)
	}
}
