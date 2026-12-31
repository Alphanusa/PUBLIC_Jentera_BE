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

// Create stores an entry, and with count what it adds to its activity.
func (r *Repository) Create(ctx context.Context, entry *audit.Log, count *audit.Count) error {
	if count == nil {
		return r.db.WithContext(ctx).Table("audit.logs").Create(entry).Error
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Table("audit.logs").Create(entry).Error; err != nil {
			return err
		}
		// First, because it makes the others that add to this activity wait. The cleanup
		// may have deleted it.
		found := tx.Exec("UPDATE audit.activities SET last_at = ? WHERE id = ?", entry.CreatedAt, count.ActivityID)
		if found.Error != nil || found.RowsAffected == 0 {
			return found.Error
		}
		return tx.Exec(`INSERT INTO audit.counts AS c (activity_id, key, step_id, action, server_id, server_name, mcp_id, mcp_name, total, failed, notable)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (activity_id, key) DO UPDATE SET total = c.total + excluded.total, failed = c.failed + excluded.failed, notable = c.notable + excluded.notable`,
			count.ActivityID, count.Key, count.StepID, count.Action, count.ServerID, count.ServerName, count.MCPID, count.MCPName, count.Total, count.Failed, count.Notable).Error
	})
}

// DeleteBefore deletes the entries created before before and the activities whose last
// entry is older than that, at most batch per
// statement until a statement deletes fewer, and returns how many it deleted. Small
// statements stay within DB_STATEMENT_TIMEOUT_SECONDS even when a lower retention
// makes many entries old at once.
func (r *Repository) DeleteBefore(ctx context.Context, before time.Time, batch int) (int64, error) {
	total, err := r.deleteAll(ctx, batch, `DELETE FROM audit.logs WHERE id IN (SELECT id FROM audit.logs WHERE created_at < ? LIMIT ?)`, before, batch)
	if err != nil {
		return total, err
	}
	n, err := r.deleteAll(ctx, batch, `DELETE FROM audit.activities WHERE id IN (SELECT id FROM audit.activities WHERE last_at < ? LIMIT ?)`, before, batch)
	return total + n, err
}

// DeleteDetails deletes the entries of actions from before then that belong to an activity
// and are not notable. The activity keeps how many there were.
func (r *Repository) DeleteDetails(ctx context.Context, before time.Time, actions []string, batch int) (int64, error) {
	return r.deleteAll(ctx, batch, `DELETE FROM audit.logs WHERE id IN (SELECT id FROM audit.logs
		WHERE activity_id IS NOT NULL AND notable = ? AND created_at < ? AND action IN ? LIMIT ?)`, false, before, actions, batch)
}

// deleteAll repeats a statement that deletes at most batch rows.
func (r *Repository) deleteAll(ctx context.Context, batch int, query string, args ...any) (int64, error) {
	var total int64
	for {
		result := r.db.WithContext(ctx).Exec(query, args...)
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
	err := r.db.WithContext(ctx).Table("audit.logs").Where("details -> 'connection' ->> 'id' = ?", connectionID.String()).
		Order("created_at DESC").Limit(limit).Find(&logs).Error
	return logs, err
}

// Page lists the entries that match filter, newest first.
func (r *Repository) Page(ctx context.Context, filter audit.Filter, params types.PaginationQueryInterface) (common.Page[audit.Log], error) {
	query := r.db.Table("audit.logs")
	for column, id := range map[string]uuid.UUID{"actor_id": filter.ActorID, "server_id": filter.ServerID, "session_id": filter.SessionID,
		"activity_id": filter.ActivityID, "step_id": filter.StepID} {
		if id != uuid.Nil {
			query = query.Where(column+" = ?", id)
		}
	}
	if filter.MCPID != uuid.Nil {
		query = query.Where("details -> 'mcp' ->> 'id' = ?", filter.MCPID.String())
	}
	if filter.NoStep {
		query = query.Where("step_id IS NULL")
	}
	if filter.Notable {
		query = query.Where("notable = ?", true)
	}
	for column, value := range map[string]string{"action": filter.Action, "outcome": filter.Outcome} {
		if value != "" {
			query = query.Where(column+" = ?", value)
		}
	}
	return common.Paginate[audit.Log](ctx, query, params)
}
