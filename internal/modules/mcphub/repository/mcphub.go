package repository

import (
	"context"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core/mcphub"
	"github.com/alphanusa/public_jentera_be/internal/common"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

func (r *Repository) servers(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("mcphub.servers")
}

func (r *Repository) Create(ctx context.Context, m *mcphub.Record) error {
	return common.StoreError(r.servers(ctx).Create(m).Error)
}

func (r *Repository) Find(ctx context.Context, id uuid.UUID) (*mcphub.Record, error) {
	var row mcphub.Record
	return &row, common.StoreError(r.servers(ctx).Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) List(ctx context.Context, owner *uuid.UUID) ([]mcphub.Record, error) {
	query := r.servers(ctx)
	if owner != nil {
		query = query.Where("owner_id = ?", *owner)
	}
	var rows []mcphub.Record
	err := query.Order("lower(name), id").Find(&rows).Error
	return rows, err
}

func (r *Repository) Update(ctx context.Context, m *mcphub.Record, columns ...string) error {
	return common.StoreError(r.servers(ctx).Where("id = ?", m.ID).Select(columns).Updates(m).Error)
}

func (r *Repository) Delete(ctx context.Context, id uuid.UUID) error {
	return r.db.WithContext(ctx).Exec("DELETE FROM mcphub.servers WHERE id = ?", id).Error
}
