package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/internal/common"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

func (r *Repository) servers(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("server.servers")
}

func (r *Repository) Installation(ctx context.Context) (id uuid.UUID, err error) {
	err = r.db.WithContext(ctx).Raw("SELECT id FROM server.installation").Row().Scan(&id)
	return id, err
}

func (r *Repository) Create(ctx context.Context, record *server.Record) error {
	return common.StoreError(r.servers(ctx).Create(record).Error)
}

// List returns every server, by name, with its latest enrollment and the number of
// terminals that have not ended.
func (r *Repository) List(ctx context.Context) ([]server.Record, error) {
	return r.fill(ctx, r.servers(ctx).Order("name"))
}

func (r *Repository) Find(ctx context.Context, id uuid.UUID) (*server.Record, error) {
	servers, err := r.fill(ctx, r.servers(ctx).Where("id = ?", id))
	if err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		return nil, core.ErrNotFound
	}
	return &servers[0], nil
}

func (r *Repository) fill(ctx context.Context, query *gorm.DB) ([]server.Record, error) {
	servers := []server.Record{}
	if err := query.Find(&servers).Error; err != nil || len(servers) == 0 {
		return servers, err
	}
	ids, byID := make([]uuid.UUID, len(servers)), map[uuid.UUID]*server.Record{}
	for i := range servers {
		ids[i], byID[servers[i].ID] = servers[i].ID, &servers[i]
	}
	var enrollments []server.Enrollment
	if err := r.db.WithContext(ctx).Raw(
		`SELECT * FROM (
			SELECT e.*, row_number() OVER (PARTITION BY e.server_id ORDER BY e.created_at DESC) AS n FROM server.enrollments AS e WHERE e.server_id IN ?
		) AS newest WHERE n = 1`, ids,
	).Scan(&enrollments).Error; err != nil {
		return nil, err
	}
	for i := range enrollments {
		byID[enrollments[i].ServerID].Enrollment = &enrollments[i]
	}
	var counts []struct {
		ServerID uuid.UUID
		N        int
	}
	if err := r.db.WithContext(ctx).Raw(
		`SELECT server_id, count(*) AS n FROM terminal.sessions WHERE server_id IN ? AND status <> 'ended' GROUP BY server_id`, ids,
	).Scan(&counts).Error; err != nil {
		return nil, err
	}
	for _, c := range counts {
		byID[c.ServerID].ActiveSessions = c.N
	}
	return servers, nil
}

// Update writes the given columns of record, and updated_at.
func (r *Repository) Update(ctx context.Context, record *server.Record, columns ...string) error {
	result := r.servers(ctx).Where("id = ?", record.ID).Select(append(columns, "updated_at")).Updates(record)
	if result.Error == nil && result.RowsAffected == 0 {
		return core.ErrNotFound
	}
	return common.StoreError(result.Error)
}

// Delete removes the server unless a terminal on it has not ended.
func (r *Repository) Delete(ctx context.Context, id uuid.UUID) (bool, error) {
	result := r.db.WithContext(ctx).Exec(
		`DELETE FROM server.servers WHERE id = ? AND NOT EXISTS (SELECT 1 FROM terminal.sessions WHERE server_id = ? AND status <> 'ended')`, id, id)
	return result.RowsAffected == 1, result.Error
}

// ReplaceEnrollment stores a new link and removes the server's unused ones.
func (r *Repository) ReplaceEnrollment(ctx context.Context, enrollment *server.Enrollment) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("DELETE FROM server.enrollments WHERE server_id = ? AND used_at IS NULL", enrollment.ServerID).Error; err != nil {
			return err
		}
		return tx.Table("server.enrollments").Create(enrollment).Error
	})
}

// UseEnrollment marks the link as used and returns its server's id, or
// core.ErrNotFound when it is unknown, used, or expired. Of two requests at the
// same time, one wins.
func (r *Repository) UseEnrollment(ctx context.Context, tokenHash []byte) (uuid.UUID, error) {
	var ids []uuid.UUID
	now := time.Now()
	err := r.db.WithContext(ctx).Raw(
		`UPDATE server.enrollments SET used_at = ? WHERE token_hash = ? AND used_at IS NULL AND expires_at > ? RETURNING server_id`,
		now, tokenHash, now).Scan(&ids).Error
	if err == nil && len(ids) == 0 {
		err = core.ErrNotFound
	}
	if err != nil {
		return uuid.Nil, err
	}
	return ids[0], nil
}
