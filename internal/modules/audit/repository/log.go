package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
)

// Repository runs this module's queries on the given database connection.
type Repository struct {
	db *gorm.DB
}

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

// Create stores an entry.
func (r *Repository) Create(ctx context.Context, entry *audit.Log) error {
	return r.db.WithContext(ctx).Table("audit.logs").Create(entry).Error
}

// DeleteBefore deletes the entries created before before, at most batch per
// statement until a statement deletes fewer, and returns how many it deleted. Small
// statements stay within DB_STATEMENT_TIMEOUT_SECONDS even when a lower retention
// makes many entries old at once.
func (r *Repository) DeleteBefore(ctx context.Context, before time.Time, batch int) (int64, error) {
	var total int64
	for {
		result := r.db.WithContext(ctx).Exec(
			`DELETE FROM audit.logs WHERE id IN (SELECT id FROM audit.logs WHERE created_at < ? LIMIT ?)`, before, batch)
		if result.Error != nil {
			return total, result.Error
		}
		total += result.RowsAffected
		if result.RowsAffected < int64(batch) {
			return total, nil
		}
	}
}

// OfConnection returns the last entries of an AI connection, newest first.
func (r *Repository) OfConnection(ctx context.Context, connectionID uuid.UUID, limit int) ([]audit.Log, error) {
	var logs []audit.Log
	err := r.db.WithContext(ctx).Table("audit.logs").Where("details @> ?::jsonb", `{"connection":{"id":"`+connectionID.String()+`"}}`).
		Order("created_at DESC").Limit(limit).Find(&logs).Error
	return logs, err
}

// Page lists the entries that match filter, newest first.
func (r *Repository) Page(ctx context.Context, filter audit.Filter, params types.PaginationQueryInterface) (common.Page[audit.Log], error) {
	query := r.db.Table("audit.logs")
	for column, id := range map[string]uuid.UUID{"actor_id": filter.ActorID, "server_id": filter.ServerID, "session_id": filter.SessionID} {
		if id != uuid.Nil {
			query = query.Where(column+" = ?", id)
		}
	}
	for column, value := range map[string]string{"action": filter.Action, "outcome": filter.Outcome} {
		if value != "" {
			query = query.Where(column+" = ?", value)
		}
	}
	return common.Paginate[audit.Log](ctx, query, params)
}
