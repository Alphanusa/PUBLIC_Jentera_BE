package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/wake"
	"github.com/alphanusa/public_jentera_be/internal/common"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

func (r *Repository) table(ctx context.Context, name string) *gorm.DB {
	return r.db.WithContext(ctx).Table("wake." + name)
}

func (r *Repository) Add(ctx context.Context, n *wake.Notice, next time.Time) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var same int64
		err := tx.Table("wake.notices").Where("chat_id = ? AND object_id = ? AND status = ? AND created_at = ?", n.ChatID, n.ObjectID, n.Status, n.CreatedAt).Count(&same).Error
		if err != nil {
			return err
		}
		if same > 0 {
			return core.ErrDuplicate
		}
		if err := tx.Table("wake.notices").Where("chat_id = ? AND object_id = ? AND seen_by IS NULL", n.ChatID, n.ObjectID).Delete(&wake.Notice{}).Error; err != nil {
			return err
		}
		if err := tx.Table("wake.notices").Create(n).Error; err != nil {
			return err
		}
		var ids []string
		err = tx.Table("wake.subscriptions").Where("chat_id = ? AND (expires_at IS NULL OR expires_at > ?)", n.ChatID, next).Pluck("id", &ids).Error
		if err != nil || len(ids) == 0 {
			return err
		}
		rows := make([]wake.Delivery, len(ids))
		for i, id := range ids {
			rows[i] = wake.Delivery{ID: core.NewID(), NoticeID: n.ID, SubscriptionID: id, NextAt: next}
		}
		return tx.Table("wake.deliveries").Create(rows).Error
	})
}

func (r *Repository) Notice(ctx context.Context, id uuid.UUID) (*wake.Notice, error) {
	var row wake.Notice
	return &row, common.StoreError(r.table(ctx, "notices").Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) Notices(ctx context.Context, chatID uuid.UUID, wait string) ([]wake.Notice, error) {
	rows := []wake.Notice{}
	err := r.table(ctx, "notices").Where("chat_id = ? AND (seen_by IS NULL OR seen_by = ?)", chatID, wait).Order("created_at, id").Find(&rows).Error
	return rows, err
}

func (r *Repository) See(ctx context.Context, ids []uuid.UUID, wait string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Table("wake.notices").Where("id IN ? AND seen_by IS NULL", ids).Update("seen_by", wait).Error; err != nil {
			return err
		}
		return tx.Table("wake.deliveries").Where("notice_id IN ?", ids).Delete(&wake.Delivery{}).Error
	})
}

func (r *Repository) Subscription(ctx context.Context, id string) (*wake.Subscription, error) {
	var row wake.Subscription
	return &row, common.StoreError(r.table(ctx, "subscriptions").Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) SaveSubscription(ctx context.Context, s *wake.Subscription) error {
	return r.table(ctx, "subscriptions").Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}).Create(s).Error
}

func (r *Repository) Sent(ctx context.Context, id string, problem *string, deliveredAt *time.Time) error {
	return r.table(ctx, "subscriptions").Where("id = ?", id).Updates(map[string]any{"last_error": problem, "delivered_at": deliveredAt}).Error
}

func (r *Repository) DeleteSubscription(ctx context.Context, id string) error {
	gone := r.table(ctx, "subscriptions").Where("id = ?", id).Delete(&wake.Subscription{})
	if gone.Error == nil && gone.RowsAffected == 0 {
		return core.ErrNotFound
	}
	return gone.Error
}

func (r *Repository) DeleteOfConnection(ctx context.Context, connectionID uuid.UUID) error {
	return r.table(ctx, "subscriptions").Where("connection_id = ?", connectionID).Delete(&wake.Subscription{}).Error
}

func (r *Repository) Deliveries(ctx context.Context, limit int) ([]wake.Delivery, error) {
	rows := []wake.Delivery{}
	return rows, r.table(ctx, "deliveries").Order("next_at, id").Limit(limit).Find(&rows).Error
}

func (r *Repository) SaveDelivery(ctx context.Context, d *wake.Delivery) error {
	return r.table(ctx, "deliveries").Where("id = ?", d.ID).Select("attempts", "next_at").Updates(d).Error
}

func (r *Repository) DeleteDelivery(ctx context.Context, id uuid.UUID) error {
	return r.table(ctx, "deliveries").Where("id = ?", id).Delete(&wake.Delivery{}).Error
}

func (r *Repository) Clean(ctx context.Context, before, now time.Time) error {
	if err := r.table(ctx, "notices").Where("created_at < ?", before).Delete(&wake.Notice{}).Error; err != nil {
		return err
	}
	return r.table(ctx, "subscriptions").Where("expires_at < ?", now).Delete(&wake.Subscription{}).Error
}

var _ wake.Repository = (*Repository)(nil)
