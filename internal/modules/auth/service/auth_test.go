package service

import (
	"context"
	"testing"
	"time"

	"template/internal/common"
	"template/internal/common/permission"
	authmw "template/internal/modules/auth/middleware"
	authrepo "template/internal/modules/auth/repository"
	userrepo "template/internal/modules/user/repository"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func TestNewRefreshToken(t *testing.T) {
	token, hash, err := newRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 43 { // 32 bytes, base64url without padding
		t.Errorf("token length = %d, want 43", len(token))
	}
	if len(hash) != 64 || hash == token {
		t.Errorf("hash = %q, want 64 hex chars different from the token", hash)
	}
	if hashRefreshToken(token) != hash {
		t.Error("hashRefreshToken(token) does not match the stored hash")
	}

	other, _, _ := newRefreshToken()
	if other == token {
		t.Error("two tokens are identical")
	}
}

func TestRefreshExpiryIsCappedByAbsoluteLimit(t *testing.T) {
	s := New(nil, nil, nil, nil, nil, nil, nil, Config{RefreshTokenTTL: 48 * time.Hour})
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	absolute := now.Add(30 * 24 * time.Hour)
	if got, want := s.refreshExpiry(now, absolute), now.Add(48*time.Hour); !got.Equal(want) {
		t.Errorf("far from the limit: expiry = %v, want %v", got, want)
	}

	absolute = now.Add(5 * time.Hour)
	if got := s.refreshExpiry(now, absolute); !got.Equal(absolute) {
		t.Errorf("near the limit: expiry = %v, want the absolute limit %v", got, absolute)
	}
}

// expiringGrant is a database that gives every user note.note.read until until,
// as seen at its own clock now: once now has passed until, the grant and its
// expiry are gone, as the queries leave expired rows out.
type expiringGrant struct {
	*fakeRepo
	until, now time.Time
}

func (r *expiringGrant) NearestExpiry(context.Context, uuid.UUID) (*time.Time, error) {
	if r.now.Before(r.until) {
		return &r.until, nil
	}
	return nil, nil
}

func (r *expiringGrant) UserGrants(context.Context, uuid.UUID) ([]permission.Grant, error) {
	if r.now.Before(r.until) {
		return []permission.Grant{{Node: "note.note.read", Value: true}}, nil
	}
	return nil, nil
}

func TestAccessTokenEndsWithTheFirstExpiringGrant(t *testing.T) {
	base, _ := newFakeRepo()
	now := time.Now()
	repo := &expiringGrant{fakeRepo: base, until: now.Add(2 * time.Minute), now: now}
	const ttl = 15 * time.Minute
	s := New(nil, nil, nil, NewPermissions(repo, fakeUsers{}, nil, testCatalog, time.Hour), nil, nil, nil, Config{SecretKey: "test-secret", AccessTokenTTL: ttl})
	user := &userrepo.User{BaseModel: common.BaseModel{ID: uuid.New()}}

	issue := func() (time.Time, bool) {
		t.Helper()
		token, err := s.generateAccessToken(context.Background(), user, &authrepo.Session{ID: uuid.New()})
		if err != nil {
			t.Fatal(err)
		}
		var claims authmw.AccessClaims
		if _, err := jwt.ParseWithClaims(token, &claims, func(*jwt.Token) (any, error) { return []byte("test-secret"), nil }); err != nil {
			t.Fatal(err)
		}
		perms, err := testCatalog.Decode(claims.Perm)
		if err != nil {
			t.Fatal(err)
		}
		return claims.ExpiresAt.Time, perms.Has("note.note.read")
	}

	// exp is in whole seconds, rounded down, so it may be up to a second early.
	exp, granted := issue()
	if exp.After(repo.until) || exp.Before(repo.until.Add(-time.Second)) || !granted {
		t.Errorf("with a 2-minute grant: exp = %v, granted = %v; want %v (to the second) and true", exp, granted, repo.until)
	}

	// By the next refresh the grant has expired: the token has the normal
	// lifetime again and no longer carries the node.
	repo.now = repo.until.Add(time.Second)
	exp, granted = issue()
	if want := time.Now().Add(ttl); exp.After(want) || exp.Before(want.Add(-2*time.Second)) || granted {
		t.Errorf("after the grant expired: exp = %v, granted = %v; want about %v and false", exp, granted, want)
	}
}
