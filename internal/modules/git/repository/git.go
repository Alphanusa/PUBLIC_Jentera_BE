package repository

import (
	"context"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core/git"
	"github.com/alphanusa/public_jentera_be/internal/common"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

func (r *Repository) apps(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("git.apps")
}

func (r *Repository) Create(ctx context.Context, a *git.Record) error {
	return common.StoreError(r.apps(ctx).Create(a).Error)
}

func (r *Repository) Find(ctx context.Context, id uuid.UUID) (*git.Record, error) {
	var row git.Record
	return &row, common.StoreError(r.apps(ctx).Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) List(ctx context.Context, owner *uuid.UUID) ([]git.Record, error) {
	query := r.apps(ctx)
	if owner != nil {
		query = query.Where("owner_id = ?", *owner)
	}
	var rows []git.Record
	err := query.Order("created_at, id").Find(&rows).Error
	return rows, err
}

func (r *Repository) Update(ctx context.Context, a *git.Record, columns ...string) error {
	return common.StoreError(r.apps(ctx).Where("id = ?", a.ID).Select(columns).Updates(a).Error)
}

func (r *Repository) Delete(ctx context.Context, id uuid.UUID) error {
	return r.db.WithContext(ctx).Exec("DELETE FROM git.apps WHERE id = ?", id).Error
}
