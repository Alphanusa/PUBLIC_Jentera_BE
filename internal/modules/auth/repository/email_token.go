package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Purposes of an email token.
const (
	PurposeVerify = "verify"
	PurposeReset  = "reset"
	// PurposeChangeEmail confirms a new address the user asked for; the token's
	// Email is that new address.
	PurposeChangeEmail = "change_email"
)

// ErrInvalidToken means the token of an email link is unknown, used, expired, or
// replaced by a newer one, or the user's email changed since it was sent.
var ErrInvalidToken = errors.New("invalid or expired token")

// EmailToken is the token of a link sent by email. Only its SHA-256 (TokenHash) is
// stored. Email is the address the link went to: the user's own, or for
// PurposeChangeEmail the new address. SessionID is the session that asked for a
// PurposeChangeEmail link: when that session ends, the database deletes the
// token, so the link dies with it (nil for the other purposes).
type EmailToken struct {
	ID        uuid.UUID  `gorm:"type:uuid;primaryKey"`
	UserID    uuid.UUID  `gorm:"type:uuid"`
	SessionID *uuid.UUID `gorm:"type:uuid"`
	Purpose   string
	Email     string
	TokenHash string `gorm:"type:char(64)"`
	ExpiresAt time.Time
	UsedAt    *time.Time
	CreatedAt time.Time
}

// TableName places the table in the auth module's Postgres schema.
func (EmailToken) TableName() string {
	return "auth.email_tokens"
}

// BeforeCreate gives a new token a UUIDv7.
func (t *EmailToken) BeforeCreate(*gorm.DB) (err error) {
	t.ID, err = uuid.NewV7()
	return err
}

// CreateEmailToken stores a new token and deletes the user's older tokens of the
// same purpose, so only the newest link works. When the user got a token of that
// purpose less than wait ago, it stores nothing and reports false, so repeated
// requests can neither flood an inbox nor keep replacing the newest link.
func (r *Repository) CreateEmailToken(ctx context.Context, token *EmailToken, wait time.Duration) (bool, error) {
	created := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// One request per user and purpose at a time, so two at once cannot both
		// pass the check below.
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", "email_tokens:"+token.UserID.String()+":"+token.Purpose).Error; err != nil {
			return err
		}
		var recent int64
		err := tx.Model(&EmailToken{}).
			Where("user_id = ? AND purpose = ? AND created_at > ?", token.UserID, token.Purpose, time.Now().Add(-wait)).
			Count(&recent).Error
		if err != nil || recent > 0 {
			return err
		}
		if err := tx.Where("user_id = ? AND purpose = ?", token.UserID, token.Purpose).Delete(&EmailToken{}).Error; err != nil {
			return err
		}
		if err := tx.Create(token).Error; err != nil {
			return err
		}
		created = true
		return nil
	})
	return created, err
}

// DeleteSpentEmailTokens deletes the email tokens whose links no longer work, and
// returns how many rows it deleted: the expired ones, and the used ones created
// more than wait ago. A used token younger than that still counts for
// CreateEmailToken's rule of one link per wait, so it is kept until then.
func (r *Repository) DeleteSpentEmailTokens(ctx context.Context, wait time.Duration) (int64, error) {
	result := r.db.WithContext(ctx).
		Where("expires_at <= now() OR (used_at IS NOT NULL AND created_at <= ?)", time.Now().Add(-wait)).
		Delete(&EmailToken{})
	return result.RowsAffected, result.Error
}

// useEmailTokenSQL marks a token used and returns its user, only when the token
// has the purpose, is unused and unexpired, and its user is active and still has
// the address the link went to. Of two concurrent uses, the second waits for the
// first's row lock and then finds used_at set.
const useEmailTokenSQL = `
UPDATE auth.email_tokens t SET used_at = @now
FROM "user".users u
WHERE t.token_hash = @hash AND t.purpose = @purpose AND t.used_at IS NULL AND t.expires_at > @now
  AND u.id = t.user_id AND u.deleted_at IS NULL AND u.email = t.email
RETURNING t.user_id`

// useEmailToken runs useEmailTokenSQL in tx and returns ErrInvalidToken when no
// token qualifies.
func useEmailToken(tx *gorm.DB, tokenHash, purpose string, now time.Time) (uuid.UUID, error) {
	var userIDs []uuid.UUID
	err := tx.Raw(useEmailTokenSQL, sql.Named("hash", tokenHash), sql.Named("purpose", purpose), sql.Named("now", now)).Scan(&userIDs).Error
	if err != nil {
		return uuid.Nil, err
	}
	if len(userIDs) == 0 {
		return uuid.Nil, ErrInvalidToken
	}
	return userIDs[0], nil
}

// The methods below change "user".users, which belongs to the user module,
// because the token must be used in the same transaction as its effect: a token
// is never spent without the change, nor the change made twice.

// VerifyEmail uses a verify token, marks its user's email verified, and returns
// the user.
func (r *Repository) VerifyEmail(ctx context.Context, tokenHash string, now time.Time) (uuid.UUID, error) {
	var userID uuid.UUID
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) (err error) {
		userID, err = useEmailToken(tx, tokenHash, PurposeVerify, now)
		if err != nil {
			return err
		}
		return tx.Exec(`UPDATE "user".users SET email_verified_at = ?, updated_at = ? WHERE id = ? AND email_verified_at IS NULL`, now, now, userID).Error
	})
	return userID, err
}

// ResetPassword uses a reset token: it sets the user's password hash, marks the
// email verified (the link proved the address), ends every session of the user
// (which deletes the change_email links those sessions asked for), and returns the
// user.
func (r *Repository) ResetPassword(ctx context.Context, tokenHash, passwordHash string, now time.Time) (uuid.UUID, error) {
	var userID uuid.UUID
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) (err error) {
		userID, err = useEmailToken(tx, tokenHash, PurposeReset, now)
		if err != nil {
			return err
		}
		err = tx.Exec(`UPDATE "user".users SET password = ?, email_verified_at = COALESCE(email_verified_at, ?), updated_at = ? WHERE id = ?`,
			passwordHash, now, now, userID).Error
		if err != nil {
			return err
		}
		return tx.Where("user_id = ?", userID).Delete(&Session{}).Error
	})
	return userID, err
}

// useChangeEmailTokenSQL marks a change_email token used and returns it, only when
// it is unused and unexpired, has the session that asked for it, and its user is
// active. Unlike useEmailTokenSQL it does not compare the token's address with
// the user's: the link went to the new address. An admin changing the user's
// email deletes the token instead (see UpdateNewEmail in the user module), and so
// does the end of the session that asked for it (see EmailToken.SessionID). A
// token stored before tokens had a session is refused, since no session end could
// take it away; the user asks for a new link.
const useChangeEmailTokenSQL = `
UPDATE auth.email_tokens t SET used_at = @now
FROM "user".users u
WHERE t.token_hash = @hash AND t.purpose = @purpose AND t.used_at IS NULL AND t.expires_at > @now
  AND t.session_id IS NOT NULL
  AND u.id = t.user_id AND u.deleted_at IS NULL
RETURNING t.id, t.user_id, t.email`

// EmailChange is an email change made with a change_email token: the user whose
// email went from OldEmail to NewEmail.
type EmailChange struct {
	UserID   uuid.UUID
	OldEmail string
	NewEmail string
}

// ChangeEmail uses a change_email token: it sets the user's email to the token's
// address, marks it verified (the link proved it), and deletes the user's other
// email tokens, whose links went to the old address or belong to older requests.
// Sessions are kept. When another active user took the address meanwhile, it
// returns gorm.ErrDuplicatedKey and the token stays unused.
func (r *Repository) ChangeEmail(ctx context.Context, tokenHash string, now time.Time) (EmailChange, error) {
	var change EmailChange
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var used []EmailToken
		err := tx.Raw(useChangeEmailTokenSQL, sql.Named("hash", tokenHash), sql.Named("purpose", PurposeChangeEmail), sql.Named("now", now)).Scan(&used).Error
		if err != nil {
			return err
		}
		if len(used) == 0 {
			return ErrInvalidToken
		}
		token := used[0]
		// Locked until the end of the transaction, so the address read is the one the
		// update below replaces.
		var oldEmail string
		if err := tx.Raw(`SELECT email FROM "user".users WHERE id = ? FOR UPDATE`, token.UserID).Scan(&oldEmail).Error; err != nil {
			return err
		}
		err = tx.Exec(`UPDATE "user".users SET email = ?, email_verified_at = ?, updated_at = ? WHERE id = ?`,
			token.Email, now, now, token.UserID).Error
		if err != nil {
			return err
		}
		change = EmailChange{UserID: token.UserID, OldEmail: oldEmail, NewEmail: token.Email}
		return tx.Where("user_id = ? AND id <> ?", token.UserID, token.ID).Delete(&EmailToken{}).Error
	})
	return change, err
}
