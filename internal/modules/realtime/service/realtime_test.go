package service

import (
	"errors"
	"testing"
	"time"

	"template/internal/common/permission"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const testSecret = "test-hmac-secret-0123456789abcdef"

func enabled() *Service {
	return New(Config{Enabled: true, HMACSecret: testSecret, TokenTTL: 15 * time.Minute})
}

func parse(t *testing.T, token string) jwt.MapClaims {
	t.Helper()
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (interface{}, error) {
		return []byte(testSecret), nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())
	if err != nil {
		t.Fatalf("token does not verify: %v", err)
	}
	return claims
}

func TestConnectionToken(t *testing.T) {
	user := uuid.New()

	token, err := enabled().ConnectionToken(user)
	if err != nil {
		t.Fatal(err)
	}
	claims := parse(t, token)
	if claims["sub"] != user.String() {
		t.Errorf("sub = %v, want %s", claims["sub"], user)
	}
	exp, _ := claims.GetExpirationTime()
	if d := time.Until(exp.Time); d < 14*time.Minute || d > 15*time.Minute {
		t.Errorf("token expires in %v, want about 15m", d)
	}
}

func TestSubscriptionTokenRules(t *testing.T) {
	rt := enabled()
	rt.RegisterNamespace("open", func(Subscriber, string) bool { return true })
	rt.RegisterNamespace("closed", func(Subscriber, string) bool { return false })
	rt.RegisterNamespace("audit", func(s Subscriber, _ string) bool { return s.Permissions.Has("audit.log.read") })
	catalog := permission.MustCatalog([]permission.Node{{Name: "audit.log.read"}})
	user := Subscriber{UserID: uuid.New()}
	auditor := Subscriber{UserID: user.UserID, Permissions: catalog.Resolve([]permission.Grant{{Node: "audit.*", Value: true}})}

	for _, tc := range []struct {
		channel string
		as      Subscriber
		ok      bool
	}{
		{"open:anything", user, true},
		{"closed:x", user, false},
		{"unregistered:x", user, false},
		{"no-namespace", user, false},
		{"personal:#" + user.UserID.String(), user, false}, // Centrifugo handles these itself
		{"audit:today", user, false},
		{"audit:today", auditor, true},
	} {
		s := tc.as
		token, err := rt.SubscriptionToken(s, tc.channel)
		if tc.ok != (err == nil) {
			t.Errorf("%s as %v: err = %v, want ok=%v", tc.channel, s.Permissions.Names(), err, tc.ok)
			continue
		}
		if !tc.ok {
			if !errors.Is(err, ErrChannelForbidden) {
				t.Errorf("%s: err = %v, want ErrChannelForbidden", tc.channel, err)
			}
			continue
		}
		claims := parse(t, token)
		if claims["sub"] != s.UserID.String() || claims["channel"] != tc.channel {
			t.Errorf("%s: claims = %v", tc.channel, claims)
		}
	}
}

func TestDisabled(t *testing.T) {
	rt := New(Config{Enabled: false, TokenTTL: 15 * time.Minute})
	rt.RegisterNamespace("open", func(Subscriber, string) bool { return true })

	if _, err := rt.ConnectionToken(uuid.New()); !errors.Is(err, ErrRealtimeDisabled) {
		t.Errorf("ConnectionToken err = %v, want ErrRealtimeDisabled", err)
	}
	if _, err := rt.SubscriptionToken(Subscriber{UserID: uuid.New()}, "open:x"); !errors.Is(err, ErrRealtimeDisabled) {
		t.Errorf("SubscriptionToken err = %v, want ErrRealtimeDisabled", err)
	}
}
