package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

// Keys identify this Jentera to push services.
type Keys struct {
	ID         int
	PublicKey  string
	PrivateKey []byte // encrypted
}

func (Keys) TableName() string { return "push.keys" }

// Subscription is where one login wants its notifications.
type Subscription struct {
	ID        uuid.UUID `gorm:"type:uuid;primaryKey"`
	LoginID   uuid.UUID `gorm:"type:uuid"`
	Endpoint  string
	P256dh    string `gorm:"column:p256dh"`
	Auth      string
	Name      string
	Kinds     []string `gorm:"serializer:json"`
	CreatedAt time.Time

	// Of the login; only read.
	UserID      uuid.UUID      `gorm:"->;type:uuid"`
	Permissions permission.Set `gorm:"->;serializer:json"`
}

func (Subscription) TableName() string { return "push.subscriptions" }

// Keys returns the stored keys, or stores keys when there are none yet.
func (r *Repository) Keys(ctx context.Context, keys Keys) (Keys, error) {
	keys.ID = 1
	if err := r.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&keys).Error; err != nil {
		return keys, err
	}
	var stored Keys
	return stored, r.db.WithContext(ctx).First(&stored, 1).Error
}

// active finds the subscriptions of logins that have not ended.
func (r *Repository) active(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("push.subscriptions AS s").Select("s.*, l.user_id, l.permissions").
		Joins("JOIN auth.logins AS l ON l.id = s.login_id").Where("l.expires_at > ?", time.Now()).Order("s.created_at DESC")
}

// List returns the subscriptions of one user, or of everyone for uuid.Nil.
func (r *Repository) List(ctx context.Context, userID uuid.UUID) ([]Subscription, error) {
	query := r.active(ctx)
	if userID != uuid.Nil {
		query = query.Where("l.user_id = ?", userID)
	}
	var list []Subscription
	return list, query.Find(&list).Error
}

// Find returns a subscription of the user, or core.ErrNotFound.
func (r *Repository) Find(ctx context.Context, userID, id uuid.UUID) (*Subscription, error) {
	var s Subscription
	err := r.active(ctx).Where("l.user_id = ? AND s.id = ?", userID, id).Take(&s).Error
	return &s, common.StoreError(err)
}

// Save stores s in place of the one of the same login and the one with the same
// endpoint. The latter passes on its id and age.
func (r *Repository) Save(ctx context.Context, s *Subscription) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var old Subscription
		err := tx.Where("endpoint = ?", s.Endpoint).Take(&old).Error
		if err == nil {
			s.ID, s.CreatedAt = old.ID, old.CreatedAt
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err := tx.Where("endpoint = ? OR login_id = ?", s.Endpoint, s.LoginID).Delete(&Subscription{}).Error; err != nil {
			return err
		}
		return tx.Create(s).Error
	})
}

func (r *Repository) SetKinds(ctx context.Context, s *Subscription) error {
	return r.db.WithContext(ctx).Model(s).Select("kinds").Updates(s).Error
}

func (r *Repository) Delete(ctx context.Context, id uuid.UUID) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&Subscription{}).Error
}
