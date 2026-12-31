package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
)

func (r *Repository) activities(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("(?) AS activities", r.db.Table("audit.activities AS a").
		Select("a.*, a.started_at AS created_at, p.purpose AS parent_purpose, s.name AS step_name").
		Joins("LEFT JOIN audit.activities AS p ON p.id = a.parent_id").Joins("LEFT JOIN audit.steps AS s ON s.id = a.step_id"))
}

// CreateActivity stores an activity.
func (r *Repository) CreateActivity(ctx context.Context, a *audit.ActivityRecord) error {
	return r.db.WithContext(ctx).Table("audit.activities").Create(a).Error
}

// Activity returns an activity by its id.
func (r *Repository) Activity(ctx context.Context, id uuid.UUID) (*audit.ActivityRecord, error) {
	var row audit.ActivityRecord
	return &row, common.StoreError(r.activities(ctx).Where("id = ?", id).Take(&row).Error)
}

// LatestActivity returns the last activity of a chat itself, not of its agents.
func (r *Repository) LatestActivity(ctx context.Context, chatID uuid.UUID) (*audit.ActivityRecord, error) {
	var row audit.ActivityRecord
	return &row, common.StoreError(r.db.WithContext(ctx).Table("audit.activities").Where("chat_id = ? AND provider IS NULL", chatID).
		Order("started_at DESC, id DESC").Take(&row).Error)
}

// EndActivity ends an activity that has not ended.
func (r *Repository) EndActivity(ctx context.Context, id uuid.UUID, at time.Time) error {
	return r.db.WithContext(ctx).Exec("UPDATE audit.activities SET ended_at = ? WHERE id = ? AND ended_at IS NULL", at, id).Error
}

// SetSession stores the terminal of the agent of an activity.
func (r *Repository) SetSession(ctx context.Context, activityID uuid.UUID, session core.Ref) error {
	return r.db.WithContext(ctx).Exec("UPDATE audit.activities SET session_id = ?, session_name = ? WHERE id = ?", session.ID, session.Name, activityID).Error
}

// SaveStep creates the step, or sets it to the stored one with the same name.
func (r *Repository) SaveStep(ctx context.Context, step *audit.StepRecord) error {
	// The update changes nothing, but makes the row that is there come back.
	return r.db.WithContext(ctx).Raw(`INSERT INTO audit.steps AS s (id, activity_id, name, started_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (activity_id, lower(name)) DO UPDATE SET name = s.name RETURNING id, activity_id, name, started_at`,
		step.ID, step.ActivityID, step.Name, step.StartedAt).Scan(step).Error
}

// SetStep makes a step the one that goes on now.
func (r *Repository) SetStep(ctx context.Context, activityID, stepID uuid.UUID) error {
	return r.db.WithContext(ctx).Exec("UPDATE audit.activities SET step_id = ? WHERE id = ?", stepID, activityID).Error
}

// Step returns a step by its id.
func (r *Repository) Step(ctx context.Context, id uuid.UUID) (*audit.StepRecord, error) {
	var row audit.StepRecord
	return &row, common.StoreError(r.db.WithContext(ctx).Table("audit.steps").Where("id = ?", id).Take(&row).Error)
}

// ActivityPage lists the activities that match filter, newest first.
func (r *Repository) ActivityPage(ctx context.Context, filter audit.ActivityFilter, params types.PaginationQueryInterface) (common.Page[audit.ActivityRecord], error) {
	query := r.activities(ctx)
	for column, id := range map[string]uuid.UUID{"connection_id": filter.ConnectionID, "chat_id": filter.ChatID, "parent_id": filter.ParentID, "session_id": filter.SessionID, "task_id": filter.TaskID} {
		if id != uuid.Nil {
			query = query.Where(column+" = ?", id)
		}
	}
	if filter.TopLevel {
		query = query.Where("parent_id IS NULL")
	}
	return common.Paginate[audit.ActivityRecord](ctx, query, params)
}

// Counts returns what activities did, the most frequent first.
func (r *Repository) Counts(ctx context.Context, activityIDs []uuid.UUID) ([]audit.Count, error) {
	rows := []audit.Count{}
	if len(activityIDs) == 0 {
		return rows, nil
	}
	return rows, r.db.WithContext(ctx).Table("audit.counts").Where("activity_id IN ?", activityIDs).Order("total DESC, key").Find(&rows).Error
}

// Steps returns the steps of an activity, the first first.
func (r *Repository) Steps(ctx context.Context, activityID uuid.UUID) ([]audit.StepRecord, error) {
	rows := []audit.StepRecord{}
	return rows, r.db.WithContext(ctx).Table("audit.steps").Where("activity_id = ?", activityID).Order("started_at, id").Find(&rows).Error
}
