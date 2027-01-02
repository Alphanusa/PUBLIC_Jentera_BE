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
	"github.com/alphanusa/public_jentera_be/internal/common/types"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

func (r *Repository) table(ctx context.Context, name string) *gorm.DB {
	return r.db.WithContext(ctx).Table("wake." + name)
}

const (
	// open is a notice that a chat still has to hear of.
	open = "seen_by IS NULL AND replaced_at IS NULL"
	// unsure is one that it was told, without a sign that the answer arrived.
	unsure = "seen_by IS NOT NULL AND confirmed_at IS NULL"
	// apart is the time between the deliveries of notices that are old already. The chat
	// takes all of them when the first one wakes it.
	apart = 30 * time.Second
	// answered is how long after a new subscription the first old notice is sent. Before it
	// has the answer to its subscription, an app does not know what the event belongs to.
	answered = 5 * time.Second
)

func (r *Repository) Add(ctx context.Context, n *wake.Notice, next time.Time) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var same []wake.Notice
		err := tx.Table("wake.notices").Where("object_id = ? AND status = ? AND created_at >= ?", n.ObjectID, n.Status, n.CreatedAt).Order("created_at DESC").Limit(1).Find(&same).Error
		if err != nil {
			return err
		}
		if len(same) > 0 {
			if old := same[0]; old.ChatID == n.ChatID || old.SeenBy != nil || old.ReplacedAt != nil {
				return core.ErrDuplicate
			}
			return move(tx, nil, &n.ObjectID, n.ConnectionID, n.ChatID, next)
		}
		var older []uuid.UUID
		if err := tx.Table("wake.notices").Where("object_id = ? AND "+open, n.ObjectID).Pluck("id", &older).Error; err != nil {
			return err
		}
		if err := end(tx, older); err != nil {
			return err
		}
		if err := tx.Table("wake.notices").Where("object_id = ? AND "+unsure, n.ObjectID).Update("confirmed_at", time.Now()).Error; err != nil {
			return err
		}
		if err := tx.Table("wake.notices").Create(n).Error; err != nil || n.SeenBy != nil {
			return err
		}
		ids, err := subscriptions(tx, n.ChatID, next)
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

// subscriptions returns those of a chat that last until then.
func subscriptions(tx *gorm.DB, chatID uuid.UUID, until time.Time) (ids []string, err error) {
	err = tx.Table("wake.subscriptions").Where("chat_id = ? AND (expires_at IS NULL OR expires_at > ?)", chatID, until).Pluck("id", &ids).Error
	return ids, err
}

// end marks open notices as over.
func end(tx *gorm.DB, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	if err := tx.Table("wake.notices").Where("id IN ?", ids).Update("replaced_at", time.Now()).Error; err != nil {
		return err
	}
	if err := tx.Table("wake.deliveries").Where("notice_id IN ?", ids).Delete(&wake.Delivery{}).Error; err != nil {
		return err
	}
	return happened(tx, ids, wake.Over, "")
}

// happened adds the same to the history of notices.
func happened(tx *gorm.DB, ids []uuid.UUID, event, detail string) error {
	rows := make([]wake.Entry, len(ids))
	for i, id := range ids {
		rows[i] = wake.Entry{ID: core.NewID(), NoticeID: id, Event: event, Detail: detail, CreatedAt: time.Now()}
	}
	return tx.Table("wake.history").Create(rows).Error
}

// catchUp makes deliveries of notices, the newest first, that waited before they had any.
func catchUp(tx *gorm.DB, notices []uuid.UUID, subscriptions []string, next time.Time) error {
	var rows []wake.Delivery
	for _, subscription := range subscriptions {
		for i, id := range notices {
			rows = append(rows, wake.Delivery{ID: core.NewID(), NoticeID: id, SubscriptionID: subscription, NextAt: next.Add(time.Duration(i) * apart)})
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return tx.Table("wake.deliveries").Create(rows).Error
}

func (r *Repository) Notice(ctx context.Context, id uuid.UUID) (*wake.Notice, error) {
	var row wake.Notice
	return &row, common.StoreError(r.table(ctx, "notices").Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) Notices(ctx context.Context, chatID uuid.UUID, wait string, began time.Time) ([]wake.Notice, error) {
	rows := []wake.Notice{}
	err := r.table(ctx, "notices").Where("chat_id = ? AND (seen_by = ? OR "+open+" OR "+unsure+" AND seen_at < ? AND NOT again)", chatID, wait, began).Order("created_at, id").Find(&rows).Error
	return rows, err
}

func (r *Repository) See(ctx context.Context, ids []uuid.UUID, wait string, began time.Time) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Table("wake.notices").Where("id IN ? AND ("+open+" OR "+unsure+" AND seen_at < ? AND NOT again)", ids, began).
			Updates(map[string]any{"seen_by": wait, "seen_at": time.Now(), "again": gorm.Expr("seen_by IS NOT NULL")}).Error
		if err != nil {
			return err
		}
		if err := tx.Table("wake.deliveries").Where("notice_id IN ?", ids).Delete(&wake.Delivery{}).Error; err != nil {
			return err
		}
		for event, again := range map[string]bool{wake.Taken: false, wake.TakenAgain: true} {
			var mine []uuid.UUID
			if err := tx.Table("wake.notices").Where("id IN ? AND seen_by = ? AND again = ?", ids, wait, again).Pluck("id", &mine).Error; err != nil {
				return err
			}
			if len(mine) > 0 {
				if err := happened(tx, mine, event, ""); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (r *Repository) Confirm(ctx context.Context, chatID uuid.UUID) error {
	if err := r.table(ctx, "notices").Where("chat_id = ? AND "+unsure, chatID).Update("confirmed_at", time.Now()).Error; err != nil {
		return err
	}
	return r.table(ctx, "deliveries").Where("accepted > 0 AND notice_id IN (SELECT id FROM wake.notices WHERE chat_id = ?)", chatID).Delete(&wake.Delivery{}).Error
}

func (r *Repository) End(ctx context.Context, id uuid.UUID) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []uuid.UUID
		if err := tx.Table("wake.notices").Where("id = ? AND "+open, id).Pluck("id", &ids).Error; err != nil {
			return err
		}
		return end(tx, ids)
	})
}

func (r *Repository) Move(ctx context.Context, from, object *uuid.UUID, connectionID, to uuid.UUID, next time.Time) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return move(tx, from, object, connectionID, to, next) })
}

func move(tx *gorm.DB, from, object *uuid.UUID, connectionID, to uuid.UUID, next time.Time) error {
	query := tx.Table("wake.notices AS n").Select("n.id, n.chat_id, c.label AS title").Joins("JOIN connection.chats AS c ON c.id = n.chat_id").
		Where("n.chat_id <> ? AND ("+open+" OR "+unsure+")", to)
	if from != nil {
		query = query.Where("n.chat_id = ?", *from)
	}
	if object != nil {
		query = query.Where("n.object_id = ?", *object)
	}
	var rows []wake.Notice // with the label of the chat as the title
	if err := query.Order("n.created_at DESC").Find(&rows).Error; err != nil || len(rows) == 0 {
		return err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, n := range rows {
		ids[i] = n.ID
		if err := happened(tx, ids[i:i+1], wake.Moved, n.Title); err != nil {
			return err
		}
	}
	err := tx.Table("wake.notices").Where("id IN ?", ids).
		Updates(map[string]any{"chat_id": to, "connection_id": connectionID, "seen_by": nil, "seen_at": nil, "again": false}).Error
	if err != nil {
		return err
	}
	if err := tx.Table("wake.deliveries").Where("notice_id IN ?", ids).Delete(&wake.Delivery{}).Error; err != nil {
		return err
	}
	live, err := subscriptions(tx, to, next)
	if err != nil {
		return err
	}
	return catchUp(tx, ids, live, next)
}

func (r *Repository) Log(ctx context.Context, e *wake.Entry) error {
	return r.table(ctx, "history").Create(e).Error
}

// Row is a notice with the name of its chat.
type Row struct {
	wake.Notice
	ChatLabel string
}

// Page lists the notices for the chats of a connection, newest first.
func (r *Repository) Page(ctx context.Context, connectionID uuid.UUID, params types.PaginationQueryInterface) (common.Page[Row], error) {
	query := r.db.Table("(?) AS notices", r.db.Table("wake.notices AS n").Select("n.*, c.label AS chat_label").Joins("JOIN connection.chats AS c ON c.id = n.chat_id")).
		Where("connection_id = ? AND (seen_by IS NULL OR seen_by <> ?)", connectionID, wake.Itself)
	return common.Paginate[Row](ctx, query, params)
}

// History returns what happened with notices, the first first.
func (r *Repository) History(ctx context.Context, notices []uuid.UUID) ([]wake.Entry, error) {
	rows := []wake.Entry{}
	if len(notices) == 0 {
		return rows, nil
	}
	return rows, r.table(ctx, "history").Where("notice_id IN ?", notices).Order("created_at, id").Find(&rows).Error
}

func (r *Repository) Subscription(ctx context.Context, id string) (*wake.Subscription, error) {
	var row wake.Subscription
	return &row, common.StoreError(r.table(ctx, "subscriptions").Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) SaveSubscription(ctx context.Context, s *wake.Subscription, isNew bool) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Table("wake.subscriptions").Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}).Create(s).Error
		if err != nil {
			return err
		}
		now := time.Now()
		if !isNew {
			return tx.Table("wake.deliveries").Where("subscription_id = ? AND accepted = 0 AND attempts > 0", s.ID).Update("next_at", now).Error
		}
		if err := tx.Table("wake.deliveries").Where("subscription_id = ?", s.ID).Delete(&wake.Delivery{}).Error; err != nil {
			return err
		}
		var ids []uuid.UUID
		if err := tx.Table("wake.notices").Where("chat_id = ? AND "+open, s.ChatID).Order("created_at DESC").Pluck("id", &ids).Error; err != nil {
			return err
		}
		return catchUp(tx, ids, []string{s.ID}, now.Add(answered))
	})
}

func (r *Repository) Sent(ctx context.Context, id string, problem *string, deliveredAt *time.Time) error {
	return r.table(ctx, "subscriptions").Where("id = ?", id).Updates(map[string]any{"last_error": problem, "delivered_at": deliveredAt}).Error
}

func (r *Repository) Lapsed(ctx context.Context, chatID uuid.UUID, now time.Time) (bool, error) {
	live, err := subscriptions(r.db.WithContext(ctx), chatID, now)
	if err != nil || len(live) > 0 {
		return false, err
	}
	var sent int64
	err = r.db.WithContext(ctx).Table("wake.history AS h").Joins("JOIN wake.notices AS n ON n.id = h.notice_id").Where("n.chat_id = ? AND h.event = ?", chatID, wake.Sent).Count(&sent).Error
	return sent > 0, err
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
	return r.table(ctx, "deliveries").Where("id = ?", d.ID).Select("attempts", "accepted", "next_at").Updates(d).Error
}

func (r *Repository) DeleteDelivery(ctx context.Context, id uuid.UUID) error {
	return r.table(ctx, "deliveries").Where("id = ?", id).Delete(&wake.Delivery{}).Error
}

func (r *Repository) Clean(ctx context.Context, before, now time.Time) error {
	if err := r.table(ctx, "notices").Where("created_at < ?", before).Delete(&wake.Notice{}).Error; err != nil {
		return err
	}
	return r.table(ctx, "subscriptions").Where("expires_at < ? AND id NOT IN (SELECT subscription_id FROM wake.deliveries)", now).Delete(&wake.Subscription{}).Error
}

var _ wake.Repository = (*Repository)(nil)
