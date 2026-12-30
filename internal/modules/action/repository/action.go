package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core/action"
	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

// Page lists the steps that match filter, newest first.
func (r *Repository) Page(ctx context.Context, filter action.Filter, params types.PaginationQueryInterface) (common.Page[action.Record], error) {
	query := r.db.Table("(?) AS actions", r.db.Table("action.actions AS a").Select("a.*, o.label AS connection_label, c.label AS chat_label").
		Joins("JOIN connection.connections AS o ON o.id = a.connection_id").Joins("LEFT JOIN connection.chats AS c ON c.id = a.chat_id"))
	for column, id := range map[string]uuid.UUID{"session_id": filter.SessionID, "chat_id": filter.ChatID, "server_id": filter.ServerID} {
		if id != uuid.Nil {
			query = query.Where(column+" = ?", id)
		}
	}
	return common.Paginate[action.Record](ctx, query, params)
}

func (r *Repository) table(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("action.actions")
}

func (r *Repository) Create(ctx context.Context, a *action.Record) error {
	return r.table(ctx).Omit("connection_label", "chat_label").Create(a).Error
}

func (r *Repository) Finish(ctx context.Context, a *action.Record) error {
	return r.table(ctx).Where("id = ?", a.ID).Select("status", "exit_code", "finished_at").Updates(a).Error
}

func (r *Repository) Abandon(ctx context.Context, at time.Time) error {
	return r.table(ctx).Where("status = ?", action.StatusRunning).Updates(map[string]any{"status": action.StatusUnknown, "finished_at": at}).Error
}
