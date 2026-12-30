package repository

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Repository menjalankan query modul ini pada koneksi database yang diberikan.
type Repository struct {
	db *gorm.DB
}

// New membuat Repository di atas koneksi database db.
func New(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

// Session adalah model GORM untuk tabel sessions. Refresh token tidak disimpan;
// yang disimpan hanya hash SHA-256-nya (TokenHash).
type Session struct {
	ID                uuid.UUID `gorm:"type:uuid;primaryKey" json:"id"`
	UserID            uuid.UUID `gorm:"type:uuid;not null" json:"user_id"`
	TokenHash         string    `gorm:"type:char(64);not null" json:"-"`
	DeviceName        string    `gorm:"type:varchar(255)" json:"device_name"`
	UserAgent         string    `gorm:"type:text" json:"user_agent"`
	IPAddress         string    `gorm:"type:varchar(45)" json:"ip_address"`
	ExpiresAt         time.Time `gorm:"not null" json:"expires_at"`
	AbsoluteExpiresAt time.Time `gorm:"not null" json:"absolute_expires_at"`
	// SudoUntil is when the session's last password confirmation expires.
	SudoUntil *time.Time `json:"-"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// TableName menempatkan tabel di schema Postgres milik modul auth.
func (Session) TableName() string {
	return "auth.sessions"
}

// BeforeCreate memberi session baru ID UUIDv7. Session dihapus permanen (tanpa
// deleted_at), jadi tidak memakai common.BaseModel.
func (s *Session) BeforeCreate(tx *gorm.DB) (err error) {
	s.ID, err = uuid.NewV7()
	return err
}

// activeAt membatasi query ke session yang belum melewati kedua batas waktunya.
func activeAt(now time.Time) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		return db.Where("expires_at > ? AND absolute_expires_at > ?", now, now)
	}
}

// CreateSession menyimpan session baru.
func (r *Repository) CreateSession(ctx context.Context, session *Session) error {
	return r.db.WithContext(ctx).Create(session).Error
}

// FindActiveSessionByTokenHash mengembalikan session aktif yang cocok dengan hash refresh token.
func (r *Repository) FindActiveSessionByTokenHash(ctx context.Context, tokenHash string) (*Session, error) {
	var session Session
	if err := r.db.WithContext(ctx).Scopes(activeAt(time.Now())).Where("token_hash = ?", tokenHash).First(&session).Error; err != nil {
		return nil, err
	}
	return &session, nil
}

// RotateSession mengganti hash refresh token dan memperpanjang expires_at, hanya jika
// hash lama masih tersimpan. Dari dua refresh serentak dengan token yang sama, hanya
// satu yang mendapat true.
func (r *Repository) RotateSession(ctx context.Context, id uuid.UUID, oldTokenHash, newTokenHash string, expiresAt time.Time) (bool, error) {
	result := r.db.WithContext(ctx).Model(&Session{}).
		Where("id = ? AND token_hash = ?", id, oldTokenHash).
		Updates(map[string]interface{}{"token_hash": newTokenHash, "expires_at": expiresAt})
	return result.RowsAffected == 1, result.Error
}

// FindActiveSessionsByUser mengembalikan seluruh session aktif milik user.
func (r *Repository) FindActiveSessionsByUser(ctx context.Context, userID uuid.UUID) ([]Session, error) {
	var sessions []Session
	if err := r.db.WithContext(ctx).Scopes(activeAt(time.Now())).Where("user_id = ?", userID).Find(&sessions).Error; err != nil {
		return nil, err
	}
	return sessions, nil
}

// DeleteSessionByTokenHash menghapus session milik refresh token tersebut (logout)
// and returns it, or nil when no session has that token.
func (r *Repository) DeleteSessionByTokenHash(ctx context.Context, tokenHash string) (*Session, error) {
	var deleted []Session
	if err := r.db.WithContext(ctx).Clauses(clause.Returning{}).Where("token_hash = ?", tokenHash).Delete(&deleted).Error; err != nil {
		return nil, err
	}
	if len(deleted) == 0 {
		return nil, nil
	}
	return &deleted[0], nil
}

// DeleteUserSession menghapus satu session, hanya jika milik user tersebut.
// Mengembalikan gorm.ErrRecordNotFound bila tidak ada yang terhapus.
func (r *Repository) DeleteUserSession(ctx context.Context, id, userID uuid.UUID) error {
	result := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", id, userID).Delete(&Session{})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// DeleteSessionsByUser menghapus seluruh session milik user (logout dari semua perangkat).
func (r *Repository) DeleteSessionsByUser(ctx context.Context, userID uuid.UUID) error {
	return r.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&Session{}).Error
}

// DeleteExpiredSessions deletes every session past either of its expiries, of
// every user, with the change_email links they asked for, and returns how many
// sessions it deleted. Such a session cannot be refreshed any more; only its
// device, IP, and user agent would be left.
func (r *Repository) DeleteExpiredSessions(ctx context.Context) (int64, error) {
	now := time.Now()
	result := r.db.WithContext(ctx).Where("expires_at <= ? OR absolute_expires_at <= ?", now, now).Delete(&Session{})
	return result.RowsAffected, result.Error
}

// SudoUntil returns until when the session holds its last password confirmation,
// when it is an active session of the user; otherwise (no confirmation, a session
// that ended or expired, or another user's) the zero time.
func (r *Repository) SudoUntil(ctx context.Context, id, userID uuid.UUID) (time.Time, error) {
	var until []sql.NullTime
	err := r.db.WithContext(ctx).Model(&Session{}).Scopes(activeAt(time.Now())).
		Where("id = ? AND user_id = ?", id, userID).Pluck("sudo_until", &until).Error
	if err != nil || len(until) == 0 {
		return time.Time{}, err
	}
	return until[0].Time, nil
}

// StartSudo records a password confirmation on an active session of the user,
// valid until until. It reports false when there is no such session.
func (r *Repository) StartSudo(ctx context.Context, id, userID uuid.UUID, until time.Time) (bool, error) {
	result := r.db.WithContext(ctx).Model(&Session{}).Scopes(activeAt(time.Now())).
		Where("id = ? AND user_id = ?", id, userID).
		Update("sudo_until", until)
	return result.RowsAffected == 1, result.Error
}
