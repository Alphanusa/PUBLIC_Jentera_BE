package service

import (
	"errors"
	"strings"
	"sync"
	"time"

	"template/internal/common/permission"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

var (
	// ErrRealtimeDisabled is returned when Centrifugo is not configured.
	ErrRealtimeDisabled = errors.New("realtime is not configured")
	// ErrChannelForbidden is returned when no namespace rule allows the channel.
	ErrChannelForbidden = errors.New("channel not allowed")
)

// Subscriber is the logged-in user asking for a subscription token, with the
// permissions from their access token.
type Subscriber struct {
	UserID      uuid.UUID
	Permissions permission.Set
}

// Rule decides whether a subscriber may listen to a channel. channel is the full
// name, for example "room:42", so a rule can look up the part after the colon.
type Rule func(s Subscriber, channel string) bool

// Config holds the Centrifugo settings from the environment.
type Config struct {
	// Enabled is false when Centrifugo is not configured; the token endpoints then
	// answer 503.
	Enabled bool
	// HMACSecret signs connection and subscription tokens
	// (CENTRIFUGO_TOKEN_HMAC_SECRET_KEY).
	HMACSecret string
	// TokenTTL matches the access token: the Centrifugo SDK asks for a new token
	// through its getToken callback when this one expires.
	TokenTTL time.Duration
}

// Service issues Centrifugo tokens and holds the per-namespace subscription rules.
type Service struct {
	cfg     Config
	rulesMu sync.RWMutex
	rules   map[string]Rule
}

// New creates the realtime service.
func New(cfg Config) *Service {
	return &Service{cfg: cfg, rules: map[string]Rule{}}
}

// RegisterNamespace sets the rule for channels named "<namespace>:...". A module
// registers the namespaces it publishes to, typically in its controller's Register:
//
//	rt.RegisterNamespace("room", func(s realtime.Subscriber, channel string) bool {
//		if s.Permissions.Has("room.room.read_all") {
//			return true
//		}
//		return rooms.IsMember(s.UserID, strings.TrimPrefix(channel, "room:"))
//	})
//
// Channels in a namespace without a rule are refused. Personal channels
// ("personal:#<user_id>") need no rule: Centrifugo itself only lets that user in.
func (s *Service) RegisterNamespace(namespace string, rule Rule) {
	s.rulesMu.Lock()
	defer s.rulesMu.Unlock()
	s.rules[namespace] = rule
}

func (s *Service) allowed(sub Subscriber, channel string) bool {
	namespace, _, found := strings.Cut(channel, ":")
	if !found {
		return false
	}
	s.rulesMu.RLock()
	rule := s.rules[namespace]
	s.rulesMu.RUnlock()
	return rule != nil && rule(sub, channel)
}

func (s *Service) sign(claims jwt.MapClaims) (string, error) {
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(s.cfg.HMACSecret))
}

// ConnectionToken returns the JWT a client passes to Centrifugo to connect as userID.
func (s *Service) ConnectionToken(userID uuid.UUID) (string, error) {
	if !s.cfg.Enabled {
		return "", ErrRealtimeDisabled
	}
	return s.sign(jwt.MapClaims{
		"sub": userID.String(),
		"exp": time.Now().Add(s.cfg.TokenTTL).Unix(),
	})
}

// SubscriptionToken returns the JWT that lets the subscriber listen to channel, if a
// registered namespace rule allows it. Centrifugo checks that "sub" matches the
// user of the connection token.
func (s *Service) SubscriptionToken(sub Subscriber, channel string) (string, error) {
	if !s.cfg.Enabled {
		return "", ErrRealtimeDisabled
	}
	if !s.allowed(sub, channel) {
		return "", ErrChannelForbidden
	}
	return s.sign(jwt.MapClaims{
		"sub":     sub.UserID.String(),
		"channel": channel,
		"exp":     time.Now().Add(s.cfg.TokenTTL).Unix(),
	})
}
