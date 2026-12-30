package repository

import (
	"context"

	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core/emergency"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

func (r *Repository) table(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("emergency.state").Where("id = 1")
}

func (r *Repository) Load(ctx context.Context) (state emergency.Record, err error) {
	return state, r.table(ctx).Take(&state).Error
}

func (r *Repository) Save(ctx context.Context, state emergency.Record) error {
	return r.table(ctx).Select("*").Updates(&state).Error
}
