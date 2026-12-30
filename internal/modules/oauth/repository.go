package oauth

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/internal/common"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// NewRepository creates a Repository on the database connection db.
func NewRepository(db *gorm.DB) *Repository { return &Repository{db: db} }

// registered is an app that registered itself.
type registered struct {
	ID           string
	Name         string
	RedirectURIs []string `gorm:"column:redirect_uris;serializer:json"`
	CreatedAt    time.Time
}

// request is an app that waits for the user's answer.
type request struct {
	ID          uuid.UUID
	ClientID    string
	App         connection.App `gorm:"embedded;embeddedPrefix:app_"`
	RedirectURI string
	State       string
	Challenge   string
	OwnerID     *uuid.UUID
	ExpiresAt   time.Time
}

// Kinds of tokens.
const (
	kindCode    = "code"
	kindAccess  = "access"
	kindRefresh = "refresh"
)

// token is a code, an access token, or a refresh token. RedirectURI and Challenge
// belong to a code.
type token struct {
	Hash         []byte
	Kind         string
	ConnectionID uuid.UUID
	ClientID     string
	RedirectURI  string
	Challenge    string
	CreatedAt    time.Time
	ExpiresAt    time.Time
	UsedAt       *time.Time
}

func (r *Repository) createClient(ctx context.Context, c *registered) error {
	return r.db.WithContext(ctx).Table("oauth.clients").Create(c).Error
}

func (r *Repository) findClient(ctx context.Context, id string) (*registered, error) {
	var c registered
	return &c, common.StoreError(r.db.WithContext(ctx).Table("oauth.clients").Where("id = ?", id).Take(&c).Error)
}

func (r *Repository) createRequest(ctx context.Context, q *request) error {
	return r.db.WithContext(ctx).Table("oauth.requests").Create(q).Error
}

// claimRequest returns an open request and binds it to the first user who asks.
func (r *Repository) claimRequest(ctx context.Context, id, user uuid.UUID) (*request, error) {
	var q request
	err := r.db.WithContext(ctx).Raw(`UPDATE oauth.requests SET owner_id = ? WHERE id = ? AND (owner_id IS NULL OR owner_id = ?) AND expires_at > ? RETURNING *`,
		user, id, user, time.Now()).Take(&q).Error
	return &q, common.StoreError(err)
}

// takeRequest is claimRequest for the answer: the request is gone after it.
func (r *Repository) takeRequest(ctx context.Context, id, user uuid.UUID) (*request, error) {
	var q request
	err := r.db.WithContext(ctx).Raw(`DELETE FROM oauth.requests WHERE id = ? AND (owner_id IS NULL OR owner_id = ?) AND expires_at > ? RETURNING *`,
		id, user, time.Now()).Take(&q).Error
	return &q, common.StoreError(err)
}

func (r *Repository) createTokens(ctx context.Context, tokens ...*token) error {
	return r.db.WithContext(ctx).Table("oauth.tokens").Create(tokens).Error
}

// useToken marks a code or refresh token as used and reports whether this was the first
// time. It returns the token as it was before.
func (r *Repository) useToken(ctx context.Context, kind string, hash []byte) (t *token, first bool, err error) {
	var row token
	now := time.Now()
	err = r.db.WithContext(ctx).Raw(`UPDATE oauth.tokens SET used_at = ? WHERE hash = ? AND kind = ? AND used_at IS NULL AND expires_at > ? RETURNING *`,
		now, hash, kind, now).Take(&row).Error
	if err = common.StoreError(err); err == nil {
		return &row, true, nil
	}
	err = r.db.WithContext(ctx).Table("oauth.tokens").Where("hash = ? AND kind = ?", hash, kind).Take(&row).Error
	return &row, false, common.StoreError(err)
}

func (r *Repository) findToken(ctx context.Context, hash []byte) (*token, error) {
	var t token
	return &t, common.StoreError(r.db.WithContext(ctx).Table("oauth.tokens").Where("hash = ?", hash).Take(&t).Error)
}

// withdraw deletes every token of a connection.
func (r *Repository) withdraw(ctx context.Context, connectionID uuid.UUID) error {
	return r.db.WithContext(ctx).Exec("DELETE FROM oauth.tokens WHERE connection_id = ?", connectionID).Error
}

// cleanup deletes what has expired, and registered apps that nobody connected.
func (r *Repository) cleanup(ctx context.Context, now time.Time) error {
	db := r.db.WithContext(ctx)
	for _, query := range []*gorm.DB{
		db.Exec("DELETE FROM oauth.tokens WHERE expires_at <= ?", now),
		db.Exec("DELETE FROM oauth.requests WHERE expires_at <= ?", now),
		db.Exec(`DELETE FROM oauth.clients AS c WHERE created_at <= ? AND NOT EXISTS
			(SELECT 1 FROM connection.connections AS x WHERE x.client_id = c.id AND x.revoked_at IS NULL)`, now.Add(-24*time.Hour)),
	} {
		if query.Error != nil {
			return query.Error
		}
	}
	return nil
}
