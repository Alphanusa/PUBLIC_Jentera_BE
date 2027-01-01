package repository

import (
	"context"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core/skill"
	"github.com/alphanusa/public_jentera_be/internal/common"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

func (r *Repository) skills(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("skill.skills")
}

func (r *Repository) Create(ctx context.Context, s *skill.Record) error {
	return common.StoreError(r.skills(ctx).Create(s).Error)
}

func (r *Repository) Find(ctx context.Context, id uuid.UUID) (*skill.Record, error) {
	var row skill.Record
	return &row, common.StoreError(r.skills(ctx).Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) List(ctx context.Context, owner uuid.UUID) ([]skill.Record, error) {
	var rows []skill.Record
	err := r.skills(ctx).Select("id, owner_id, name, about, needs, worker, leader, enabled, active, scripts, proposal, created_at, updated_at").Where("owner_id = ?", owner).Order("name").Find(&rows).Error
	return rows, err
}

func (r *Repository) Update(ctx context.Context, s *skill.Record) error {
	return common.StoreError(r.skills(ctx).Where("id = ?", s.ID).Omit("id", "owner_id", "created_at").Select("*").Updates(s).Error)
}

func (r *Repository) Delete(ctx context.Context, id uuid.UUID) error {
	return r.db.WithContext(ctx).Exec("DELETE FROM skill.skills WHERE id = ?", id).Error
}
