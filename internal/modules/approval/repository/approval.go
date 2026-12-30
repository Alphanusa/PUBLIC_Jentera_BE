package repository

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/approval"
	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

// Filter narrows the list; a zero field matches every request.
type Filter struct {
	Status   string
	ServerID uuid.UUID
}

// Page lists the requests that match filter: newest first, but pending ones by when
// they expire.
func (r *Repository) Page(ctx context.Context, filter Filter, params types.PaginationQueryInterface) (common.Page[approval.Record], error) {
	query := r.requests(ctx)
	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}
	if filter.ServerID != uuid.Nil {
		query = query.Where("server_id = ?", filter.ServerID)
	}
	if filter.Status == approval.StatusPending {
		query = query.Order("expires_at")
	}
	return common.Paginate[approval.Record](ctx, query, params)
}

// named adds server_name, in a subquery so that no other column becomes ambiguous.
func (r *Repository) named(ctx context.Context, table string) *gorm.DB {
	return r.db.WithContext(ctx).Table("(?) AS rows", r.db.Table(table+" AS t").
		Select("t.*, v.name AS server_name").Joins("JOIN server.servers AS v ON v.id = t.server_id"))
}

func (r *Repository) requests(ctx context.Context) *gorm.DB {
	return r.named(ctx, "approval.requests")
}

func (r *Repository) Create(ctx context.Context, request *approval.Record) error {
	return common.StoreError(r.db.WithContext(ctx).Table("approval.requests").Create(request).Error)
}

func (r *Repository) Find(ctx context.Context, id uuid.UUID) (*approval.Record, error) {
	var row approval.Record
	return &row, common.StoreError(r.requests(ctx).Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) FindNonce(ctx context.Context, serverID uuid.UUID, nonce string) (*approval.Record, error) {
	var row approval.Record
	return &row, common.StoreError(r.requests(ctx).Where("server_id = ? AND nonce = ?", serverID, nonce).Take(&row).Error)
}

func (r *Repository) CountPending(ctx context.Context, serverID uuid.UUID) (int, error) {
	var n int64
	err := r.db.WithContext(ctx).Table("approval.requests").Where("server_id = ? AND status = ?", serverID, approval.StatusPending).Count(&n).Error
	return int(n), err
}

func (r *Repository) OfConnection(ctx context.Context, connectionID uuid.UUID, limit int) ([]approval.Record, error) {
	var rows []approval.Record
	err := r.requests(ctx).Where("connection_id = ?", connectionID).Order("created_at DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

// Pending returns the ids of all pending requests.
func (r *Repository) Pending(ctx context.Context) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := r.db.WithContext(ctx).Table("approval.requests").Where("status = ?", approval.StatusPending).Pluck("id", &ids).Error
	return ids, err
}

func (r *Repository) Decide(ctx context.Context, request *approval.Record, rule *approval.Rule) (ok bool, err error) {
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Table("approval.requests").Where("id = ? AND status = ? AND expires_at > ?", request.ID, approval.StatusPending, time.Now()).
			Select("status", "rule_id", "decided_by_id", "decided_by_name", "decided_at", "confirmation").Updates(request)
		ok = result.RowsAffected == 1
		if result.Error != nil || !ok || rule == nil {
			return result.Error
		}
		return tx.Table("approval.rules").Create(rule).Error
	})
	return ok, err
}

func (r *Repository) Move(ctx context.Context, id uuid.UUID, from, to string) (bool, error) {
	result := r.db.WithContext(ctx).Exec("UPDATE approval.requests SET status = ? WHERE id = ? AND status = ?", to, id, from)
	return result.RowsAffected == 1, result.Error
}

func (r *Repository) Delivered(ctx context.Context, id uuid.UUID, at time.Time) error {
	return r.db.WithContext(ctx).Exec("UPDATE approval.requests SET delivered_at = ? WHERE id = ?", at, id).Error
}

func (r *Repository) Expire(ctx context.Context, now time.Time) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := r.db.WithContext(ctx).Raw("UPDATE approval.requests SET status = ? WHERE status = ? AND expires_at <= ? RETURNING id",
		approval.StatusExpired, approval.StatusPending, now).Scan(&ids).Error
	return ids, err
}

func (r *Repository) Rules(ctx context.Context) ([]approval.Rule, error) {
	var rules []approval.Rule
	err := r.named(ctx, "approval.rules").Where("revoked_at IS NULL").Order("created_at DESC").Find(&rules).Error
	return rules, err
}

func (r *Repository) FindRule(ctx context.Context, serverID uuid.UUID, exe string, argv []string) (*approval.Rule, error) {
	raw, err := json.Marshal(argv)
	if err != nil {
		return nil, err
	}
	var rule approval.Rule
	err = r.named(ctx, "approval.rules").Where("server_id = ? AND exe = ? AND argv = ?::jsonb AND revoked_at IS NULL", serverID, exe, string(raw)).
		Order("created_at").Take(&rule).Error
	return &rule, common.StoreError(err)
}

// RevokeRule ends every rule in force for the same command, because allowing a command
// twice makes two that look alike.
func (r *Repository) RevokeRule(ctx context.Context, id uuid.UUID, at time.Time) (*approval.Rule, error) {
	var rule approval.Rule
	if err := r.named(ctx, "approval.rules").Where("id = ? AND revoked_at IS NULL", id).Take(&rule).Error; err != nil {
		return nil, common.StoreError(err)
	}
	result := r.db.WithContext(ctx).Exec(`UPDATE approval.rules AS r SET revoked_at = ? FROM approval.rules AS x
		WHERE x.id = ? AND r.server_id = x.server_id AND r.exe = x.exe AND r.argv = x.argv AND r.revoked_at IS NULL`, at, id)
	if result.Error == nil && result.RowsAffected == 0 {
		return nil, core.ErrNotFound
	}
	return &rule, result.Error
}

func (r *Repository) SudoConfirmation(ctx context.Context) (level string, err error) {
	err = r.db.WithContext(ctx).Raw("SELECT sudo_confirmation FROM approval.settings WHERE id = 1").Row().Scan(&level)
	return level, err
}

func (r *Repository) SetSudoConfirmation(ctx context.Context, from, to string) (bool, error) {
	result := r.db.WithContext(ctx).Exec("UPDATE approval.settings SET sudo_confirmation = ? WHERE id = 1 AND sudo_confirmation = ?", to, from)
	return result.RowsAffected == 1, result.Error
}
