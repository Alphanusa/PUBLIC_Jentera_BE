package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core/recording"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

func (r *Repository) chunks(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("recording.chunks")
}

func (r *Repository) Days(ctx context.Context) (days int, err error) {
	err = r.db.WithContext(ctx).Raw("SELECT days FROM recording.settings WHERE id = 1").Row().Scan(&days)
	return days, err
}

func (r *Repository) SetDays(ctx context.Context, days int) error {
	return r.db.WithContext(ctx).Exec("UPDATE recording.settings SET days = ? WHERE id = 1", days).Error
}

func (r *Repository) Add(ctx context.Context, chunk *recording.Chunk) error {
	return r.chunks(ctx).Create(chunk).Error
}

func (r *Repository) Next(ctx context.Context, sessionID, after uuid.UUID, limit int) ([]recording.Chunk, error) {
	var chunks []recording.Chunk
	err := r.chunks(ctx).Where("session_id = ? AND id > ?", sessionID, after).Order("id").Limit(limit).Find(&chunks).Error
	return chunks, err
}

func (r *Repository) Delete(ctx context.Context, sessionID uuid.UUID) (int64, error) {
	result := r.chunks(ctx).Where("session_id = ?", sessionID).Delete(&recording.Chunk{})
	return result.RowsAffected, result.Error
}

func (r *Repository) DeleteBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	result := r.chunks(ctx).Where("created_at < ?", cutoff).Delete(&recording.Chunk{})
	return result.RowsAffected, result.Error
}
