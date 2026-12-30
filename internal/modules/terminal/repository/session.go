package repository

import (
	"context"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core/terminal"
	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

// Page lists the sessions that match filter, newest first.
func (r *Repository) Page(ctx context.Context, filter terminal.Filter, params types.PaginationQueryInterface) (common.Page[terminal.Record], error) {
	return common.Paginate[terminal.Record](ctx, r.query(filter), params)
}

func (r *Repository) query(filter terminal.Filter) *gorm.DB {
	// A subquery, so that "id" and "created_at" of Paginate are not ambiguous.
	query := r.db.Table("(?) AS sessions", r.db.Table("terminal.sessions AS t").
		Select("t.*, v.name AS server_name, v.platform AS server_platform, o.label AS connection_label, c.label AS chat_label, p.id AS project_id, p.name AS project_name, w.id AS chat_connection_id, w.label AS chat_connection_label").
		Joins("JOIN server.servers AS v ON v.id = t.server_id").
		Joins("LEFT JOIN connection.connections AS o ON o.id = t.connection_id").
		Joins("LEFT JOIN connection.chats AS c ON c.id = t.chat_id").
		Joins("LEFT JOIN connection.connections AS w ON w.id = c.connection_id").
		Joins("LEFT JOIN connection.projects AS p ON p.id = c.project_id"))
	if filter.ServerID != uuid.Nil {
		query = query.Where("server_id = ?", filter.ServerID)
	}
	if filter.Active != nil {
		if *filter.Active {
			query = query.Where("status <> ?", terminal.StatusEnded)
		} else {
			query = query.Where("status = ?", terminal.StatusEnded)
		}
	}
	if filter.ProjectID != uuid.Nil {
		query = query.Where("project_id = ?", filter.ProjectID)
	}
	if filter.ChatID != uuid.Nil {
		query = query.Where("chat_id = ?", filter.ChatID)
	}
	if filter.ConnectionID != uuid.Nil {
		query = query.Where("connection_id = ?", filter.ConnectionID)
	}
	if filter.VisibleTo != uuid.Nil {
		query = query.Where("(connection_id = ? OR chat_connection_id = ? OR id IN ?)", filter.VisibleTo, filter.VisibleTo, filter.IDs)
	}
	switch filter.Origin {
	case terminal.OriginAI:
		query = query.Where("connection_id IS NOT NULL")
	case terminal.OriginManual:
		query = query.Where("connection_id IS NULL")
	}
	return query
}

// Recent returns the sessions that match filter, the last active first.
func (r *Repository) Recent(ctx context.Context, filter terminal.Filter, limit int) ([]terminal.Record, error) {
	var sessions []terminal.Record
	err := r.query(filter).WithContext(ctx).Order("last_activity_at DESC").Limit(limit).Find(&sessions).Error
	return sessions, err
}

func (r *Repository) Find(ctx context.Context, id uuid.UUID) (*terminal.Record, error) {
	var session terminal.Record
	err := r.query(terminal.Filter{}).WithContext(ctx).Where("id = ?", id).Take(&session).Error
	return &session, common.StoreError(err)
}

// Unfinished returns the sessions that had not ended when Jentera stopped.
func (r *Repository) Unfinished(ctx context.Context) ([]terminal.Record, error) {
	var sessions []terminal.Record
	active := true
	err := r.query(terminal.Filter{Active: &active}).WithContext(ctx).Find(&sessions).Error
	return sessions, err
}

func (r *Repository) Create(ctx context.Context, session *terminal.Record) error {
	return r.db.WithContext(ctx).Table("terminal.sessions").Omit("server_name", "server_platform").Create(session).Error
}

// Save writes everything that changes during a session's life.
func (r *Repository) Save(ctx context.Context, session *terminal.Record) error {
	return r.db.WithContext(ctx).Table("terminal.sessions").Where("id = ?", session.ID).Select("status", "ended_reason", "cols", "rows",
		"control_id", "control_name", "control_kind", "control_since", "control_local", "chat_id", "recording", "last_activity_at", "ended_at").Updates(session).Error
}
