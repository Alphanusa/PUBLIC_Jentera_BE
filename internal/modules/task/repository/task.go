package repository

import (
	"context"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core/task"
	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

func (r *Repository) table(ctx context.Context, name string) *gorm.DB {
	return r.db.WithContext(ctx).Table("task." + name)
}

func (r *Repository) lists(ctx context.Context, f task.Filter) *gorm.DB {
	query := r.db.WithContext(ctx).Table("(?) AS lists", r.db.Table("task.lists AS l").
		Select("l.*, c.label AS connection_label, h.label AS chat_label, p.id AS project_id, p.name AS project_name").
		Joins("JOIN connection.connections AS c ON c.id = l.connection_id").Joins("JOIN connection.chats AS h ON h.id = l.chat_id").
		Joins("LEFT JOIN connection.projects AS p ON p.id = h.project_id"))
	switch {
	case f.ConnectionID != uuid.Nil && len(f.IDs) > 0:
		query = query.Where("connection_id = ? OR id IN ?", f.ConnectionID, f.IDs)
	case f.ConnectionID != uuid.Nil:
		query = query.Where("connection_id = ?", f.ConnectionID)
	}
	if f.ChatID != uuid.Nil {
		query = query.Where("chat_id = ?", f.ChatID)
	}
	if f.ProjectID != uuid.Nil {
		query = query.Where("project_id = ?", f.ProjectID)
	}
	if f.Active != nil {
		query = query.Where("(ended_at IS NULL) = ?", *f.Active)
	}
	if !f.OpenSince.IsZero() {
		query = query.Where("ended_at IS NULL OR ended_at >= ?", f.OpenSince)
	}
	return query
}

func (r *Repository) Create(ctx context.Context, l *task.ListRecord, tasks []task.Record) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Table("task.lists").Create(l).Error; err != nil {
			return common.StoreError(err)
		}
		return tx.Table("task.tasks").Create(tasks).Error
	})
}

func (r *Repository) one(query *gorm.DB) (*task.ListRecord, error) {
	var row task.ListRecord
	return &row, common.StoreError(query.Take(&row).Error)
}

func (r *Repository) ByKey(ctx context.Context, connectionID uuid.UUID, key string) (*task.ListRecord, error) {
	return r.one(r.lists(ctx, task.Filter{ConnectionID: connectionID}).Where("idempotency_key = ?", key))
}

func (r *Repository) List(ctx context.Context, id uuid.UUID) (*task.ListRecord, error) {
	return r.one(r.lists(ctx, task.Filter{}).Where("id = ?", id))
}

func (r *Repository) Lists(ctx context.Context, filter task.Filter, limit int) ([]task.ListRecord, error) {
	rows := []task.ListRecord{}
	return rows, r.lists(ctx, filter).Order("created_at DESC, id DESC").Limit(limit).Find(&rows).Error
}

// Page lists the lists that match filter, newest first.
func (r *Repository) Page(ctx context.Context, filter task.Filter, params types.PaginationQueryInterface) (common.Page[task.ListRecord], error) {
	return common.Paginate[task.ListRecord](ctx, r.lists(ctx, filter), params)
}

func (r *Repository) Open(ctx context.Context) ([]task.ListRecord, error) {
	rows := []task.ListRecord{}
	return rows, r.lists(ctx, task.Filter{Active: new(true)}).
		Where("EXISTS (SELECT 1 FROM task.tasks AS t WHERE t.list_id = lists.id AND t.status NOT IN ?)", []string{task.Done, task.Cancelled, task.Failed, task.Review}).
		Order("created_at, id").Find(&rows).Error
}

func (r *Repository) SaveList(ctx context.Context, l *task.ListRecord) error {
	return r.table(ctx, "lists").Where("id = ?", l.ID).Select("status", "held", "max_parallel", "revision", "ended_at").Updates(l).Error
}

func (r *Repository) Hand(ctx context.Context, id, chatID uuid.UUID, activityID *uuid.UUID) error {
	return r.table(ctx, "lists").Where("id = ?", id).Updates(map[string]any{"chat_id": chatID, "activity_id": activityID}).Error
}

func (r *Repository) Task(ctx context.Context, id uuid.UUID) (*task.Record, error) {
	var row task.Record
	return &row, common.StoreError(r.table(ctx, "tasks").Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) Tasks(ctx context.Context, listIDs []uuid.UUID) ([]task.Record, error) {
	rows := []task.Record{}
	return rows, r.table(ctx, "tasks").Where("list_id IN ?", listIDs).Order("list_id, position").Find(&rows).Error
}

func (r *Repository) SaveTask(ctx context.Context, t *task.Record) error {
	return r.table(ctx, "tasks").Where("id = ?", t.ID).Select("*").Omit("id", "list_id", "created_at").Updates(t).Error
}

func (r *Repository) Queued(ctx context.Context) (map[uuid.UUID]int, error) {
	var rows []struct {
		AccountID uuid.UUID
		Count     int
	}
	err := r.table(ctx, "tasks").Select("account_id, count(*) AS count").Where("status = ?", task.Queued).Group("account_id").Find(&rows).Error
	counts := map[uuid.UUID]int{}
	for _, row := range rows {
		counts[row.AccountID] = row.Count
	}
	return counts, err
}

var _ task.Repository = (*Repository)(nil)
