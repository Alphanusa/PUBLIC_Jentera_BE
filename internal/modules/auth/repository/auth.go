package repository

import (
	"context"
	"time"

	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

// User is someone who has logged in, identified by the provider's Sub.
type User struct {
	ID          uuid.UUID `gorm:"type:uuid;primaryKey"`
	Sub         string
	Name        string
	Email       string
	CreatedAt   time.Time
	LastLoginAt time.Time
}

func (User) TableName() string { return "auth.users" }

// Login is one logged-in browser or app.
type Login struct {
	ID           uuid.UUID `gorm:"type:uuid;primaryKey"`
	UserID       uuid.UUID `gorm:"type:uuid"`
	User         User
	App          bool
	Background   bool   // of nobody: it only keeps the permissions of the user known
	Name         string // of the device
	TokenHash    []byte
	Permissions  permission.Set `gorm:"serializer:json"`
	RefreshToken []byte         // encrypted; nil when the provider gave none
	CheckedAt    time.Time
	CreatedAt    time.Time
	ExpiresAt    time.Time
}

func (Login) TableName() string { return "auth.logins" }

// SaveUser creates the user with this Sub, or updates their name, email, and last
// login. user.ID is set to the stored id.
func (r *Repository) SaveUser(ctx context.Context, user *User) error {
	return r.db.WithContext(ctx).Clauses(
		clause.OnConflict{Columns: []clause.Column{{Name: "sub"}}, DoUpdates: clause.AssignmentColumns([]string{"name", "email", "last_login_at"})},
		clause.Returning{Columns: []clause.Column{{Name: "id"}, {Name: "created_at"}}},
	).Create(user).Error
}

func (r *Repository) CreateLogin(ctx context.Context, login *Login) error {
	return r.db.WithContext(ctx).Omit("User").Create(login).Error
}

// FindLogin returns the login with its user, unless it has expired.
func (r *Repository) FindLogin(ctx context.Context, tokenHash []byte) (*Login, error) {
	var login Login
	err := r.db.WithContext(ctx).Joins("User").Where("token_hash = ? AND expires_at > ? AND NOT background", tokenHash, time.Now()).First(&login).Error
	return &login, err
}

// FindLoginByID returns the login with its user, or core.ErrNotFound when it has ended.
func (r *Repository) FindLoginByID(ctx context.Context, id uuid.UUID) (*Login, error) {
	var login Login
	err := r.db.WithContext(ctx).Joins("User").Where("logins.id = ? AND expires_at > ? AND NOT background", id, time.Now()).First(&login).Error
	return &login, common.StoreError(err)
}

// Logins returns the logins of a user, newest first.
func (r *Repository) Logins(ctx context.Context, userID uuid.UUID) ([]Login, error) {
	var logins []Login
	err := r.db.WithContext(ctx).Where("user_id = ? AND expires_at > ? AND NOT background", userID, time.Now()).Order("created_at DESC").Find(&logins).Error
	return logins, err
}

// LoginsToCheck returns the logins whose permissions were last read before before.
func (r *Repository) LoginsToCheck(ctx context.Context, before time.Time) ([]Login, error) {
	var logins []Login
	err := r.db.WithContext(ctx).Joins("User").Where("checked_at < ? AND (expires_at > ? OR background) AND refresh_token IS NOT NULL", before, time.Now()).Find(&logins).Error
	return logins, err
}

// UpdateLogin stores the result of a permission check.
func (r *Repository) UpdateLogin(ctx context.Context, login *Login) error {
	return r.db.WithContext(ctx).Model(login).Select("permissions", "refresh_token", "checked_at").Updates(login).Error
}

func (r *Repository) DeleteLogin(ctx context.Context, id uuid.UUID) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&Login{}).Error
}

// ExpiredLogins returns the logins whose time is over.
func (r *Repository) ExpiredLogins(ctx context.Context) ([]Login, error) {
	var logins []Login
	err := r.db.WithContext(ctx).Where("expires_at <= ? AND NOT background", time.Now()).Find(&logins).Error
	return logins, err
}

// OtherLogins reports whether the user of login has another one that keeps their
// permissions known.
func (r *Repository) OtherLogins(ctx context.Context, login *Login) (bool, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&Login{}).Where("user_id = ? AND id <> ? AND (expires_at > ? OR background)", login.UserID, login.ID, time.Now()).Count(&n).Error
	return n > 0, err
}

// ToBackground takes a login away from its device.
func (r *Repository) ToBackground(ctx context.Context, id uuid.UUID, tokenHash []byte) error {
	return r.db.WithContext(ctx).Exec("UPDATE auth.logins SET background = TRUE, token_hash = ? WHERE id = ?", tokenHash, id).Error
}

// Permissions returns what the user may do as last read from the provider: nothing
// without a login.
func (r *Repository) Permissions(ctx context.Context, userID uuid.UUID) (permission.Set, error) {
	var logins []Login
	err := r.db.WithContext(ctx).Where("user_id = ? AND (expires_at > ? OR background)", userID, time.Now()).Order("checked_at DESC").Limit(1).Find(&logins).Error
	if err != nil || len(logins) == 0 {
		return permission.Set{}, err
	}
	return logins[0].Permissions, nil
}
