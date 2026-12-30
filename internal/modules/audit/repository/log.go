package repository

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Repository runs this module's queries on the given database connection.
type Repository struct {
	db *gorm.DB
}

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

// Log is one entry of the security audit log. ActorID is the user who acted and
// TargetID the user it affected; nil when there is none. Details is a JSON object
// and never holds a password, token, link, or token hash. Entries are never changed,
// only deleted after the retention period, so there is no updated_at or deleted_at.
type Log struct {
	ID        uuid.UUID       `gorm:"type:uuid;primaryKey" json:"id"`
	CreatedAt time.Time       `json:"created_at"`
	Action    string          `json:"action"`
	ActorID   *uuid.UUID      `gorm:"type:uuid" json:"actor_id"`
	TargetID  *uuid.UUID      `gorm:"type:uuid" json:"target_id"`
	IP        string          `json:"ip"`
	UserAgent string          `json:"user_agent"`
	RequestID string          `json:"request_id"`
	Details   json.RawMessage `gorm:"type:jsonb" json:"details"`
}

// TableName places the table in the audit module's Postgres schema.
func (Log) TableName() string {
	return "audit.logs"
}

// BeforeCreate gives a new entry a UUIDv7, like the other tables. Its order is not
// the write order: an id is made when the write starts, not when it commits, and
// entries of other replicas in the same millisecond are not in the order they
// were written. Lists order by created_at, then by id only to break ties.
func (l *Log) BeforeCreate(*gorm.DB) (err error) {
	l.ID, err = uuid.NewV7()
	return err
}

// Create stores an entry.
func (r *Repository) Create(ctx context.Context, log *Log) error {
	return r.db.WithContext(ctx).Create(log).Error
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

// Filter narrows the list of entries; a zero field matches every entry.
type Filter struct {
	ActorID  uuid.UUID
	TargetID uuid.UUID
	Action   string
}

// ListQuery returns the base query for listing (paginating) the entries that match
// filter; common.Paginate adds the created_at range and the order.
func (r *Repository) ListQuery(filter Filter) *gorm.DB {
	query := r.db.Model(&Log{})
	if filter.ActorID != uuid.Nil {
		query = query.Where("actor_id = ?", filter.ActorID)
	}
	if filter.TargetID != uuid.Nil {
		query = query.Where("target_id = ?", filter.TargetID)
	}
	if filter.Action != "" {
		query = query.Where("action = ?", filter.Action)
	}
	return query
}
