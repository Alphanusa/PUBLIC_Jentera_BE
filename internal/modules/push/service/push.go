// Package service sends notifications to phones and browsers with Web Push: RFC 8030,
// 8291, and 8292. The push service in between cannot read them.
package service

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/internal/modules/push/repository"
)

// Kinds of notifications.
const (
	KindApproval     = "approval"
	KindAgentWaiting = "agent_waiting"
	KindAgentDone    = "agent_done"
	KindAgentFailed  = "agent_failed"
	KindAILogin      = "ai_login"
	kindTest         = "test"
)

const (
	keyLabel    = "push private key"
	sendTimeout = 10 * time.Second
	// keepFor is how long a push service keeps a notification for a phone that is off.
	keepFor = 24 * time.Hour
)

// retries are the waits before trying again when a push service has a problem.
var retries = []time.Duration{2 * time.Second, 10 * time.Second}

// Notification tells people that something needs them. It is shown on locked screens, so
// it must not contain commands or secrets.
type Notification struct {
	UserID     uuid.UUID // uuid.Nil: everyone
	Permission string    // only for logins that have it; "": for all
	Kind       string
	ID         uuid.UUID // of the request, session, or task
	Title      string
	Body       string
	Path       string     // in the web app
	ExpiresAt  *time.Time // when it stops being useful
}

// message is what the device receives, documented in docs/aplikasi.md.
type message struct {
	Type      string     `json:"type"`
	ID        *uuid.UUID `json:"id"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	Path      string     `json:"path"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// Service sends notifications.
type Service struct {
	repo      *repository.Repository
	vault     *core.Vault
	publicURL string
	local     bool // push services may be on this network and without TLS
	client    *http.Client

	ctx        context.Context
	public     string
	privateKey string
}

// New creates the service. publicURL tells push services whom to contact. local is only
// for development: without it nobody can make Jentera call addresses inside its network.
func New(repo *repository.Repository, vault *core.Vault, publicURL string, local bool) *Service {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	if !local {
		// Checked at the connection, after the name was resolved.
		dialer.Control = func(_, address string, _ syscall.RawConn) error { return publicAddress(address) }
	}
	return &Service{repo: repo, vault: vault, publicURL: publicURL, local: local, ctx: context.Background(), client: &http.Client{
		Timeout:       sendTimeout,
		Transport:     &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: 5 * time.Second, IdleConnTimeout: time.Minute, ForceAttemptHTTP2: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// notPublic are the ranges that netip does not already call private, loopback, or such.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"),
	// IPv6 addresses with an IPv4 address inside.
	netip.MustParsePrefix("::/96"), netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"),
}

func publicAddress(address string) error {
	target, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := target.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || slices.ContainsFunc(notPublic, func(p netip.Prefix) bool { return p.Contains(ip) }) {
		return fmt.Errorf("%s is not a public address", ip)
	}
	return nil
}

// Start reads the keys, or makes them the first time. Nothing is retried after ctx ends.
func (s *Service) Start(ctx context.Context) error {
	private, public, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		return err
	}
	keys, err := s.repo.Keys(ctx, repository.Keys{PublicKey: public, PrivateKey: s.vault.Seal(keyLabel, []byte(private))})
	if err != nil {
		return err
	}
	raw, err := s.vault.Open(keyLabel, keys.PrivateKey)
	if err != nil {
		return err
	}
	s.ctx, s.public, s.privateKey = ctx, keys.PublicKey, string(raw)
	return nil
}

// PublicKey is what devices need to subscribe.
func (s *Service) PublicKey() string { return s.public }

func (s *Service) List(ctx context.Context, userID uuid.UUID) ([]repository.Subscription, error) {
	return s.repo.List(ctx, userID)
}

func invalid(why string) error {
	return core.NewError(http.StatusBadRequest, "validation_error", why)
}

func decode(key string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(key, "="))
}

// Subscribe sends the notifications of a login to sub from now on.
func (s *Service) Subscribe(ctx context.Context, sub *repository.Subscription) error {
	endpoint, err := url.Parse(sub.Endpoint)
	if err != nil || endpoint.Host == "" || endpoint.User != nil || endpoint.Scheme != "https" && (!s.local || endpoint.Scheme != "http") {
		return invalid("endpoint harus alamat https")
	}
	point, err := decode(sub.P256dh)
	if err == nil {
		_, err = ecdh.P256().NewPublicKey(point)
	}
	if err != nil {
		return invalid("keys.p256dh bukan public key P-256")
	}
	if secret, err := decode(sub.Auth); err != nil || len(secret) != 16 {
		return invalid("keys.auth harus 16 byte")
	}
	sub.ID, sub.CreatedAt = core.NewID(), time.Now()
	return s.repo.Save(ctx, sub)
}

// SetKinds chooses what a subscription of the user receives.
func (s *Service) SetKinds(ctx context.Context, userID, id uuid.UUID, kinds []string) (*repository.Subscription, error) {
	sub, err := s.repo.Find(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	sub.Kinds = kinds
	return sub, s.repo.SetKinds(ctx, sub)
}

// Unsubscribe ends a subscription of the user.
func (s *Service) Unsubscribe(ctx context.Context, userID, id uuid.UUID) error {
	if _, err := s.repo.Find(ctx, userID, id); err != nil {
		return err
	}
	return s.repo.Delete(ctx, id)
}

// Test sends a notification to a subscription of the user and waits for the answer.
func (s *Service) Test(ctx context.Context, userID, id uuid.UUID) error {
	sub, err := s.repo.Find(ctx, userID, id)
	if err != nil {
		return err
	}
	if _, err := s.send(ctx, sub, Notification{Kind: kindTest, Title: "Notifikasi Jentera menyala", Body: "Perangkat ini akan diberi tahu saat ada yang menunggu.", Path: "/"}); err != nil {
		slog.Warn("Sending a test notification failed", "subscription_id", id, "error", err)
		return core.NewError(http.StatusBadGateway, "push_failed", "Layanan notifikasi perangkat ini menolak. Matikan lalu nyalakan lagi notifikasinya")
	}
	return nil
}

// Send notifies everyone who wants to know n. It returns at once; what fails is logged.
func (s *Service) Send(ctx context.Context, n Notification) {
	ctx = context.WithoutCancel(ctx)
	core.Background.Go("Sending notifications failed", func() {
		list, err := s.repo.List(ctx, n.UserID)
		if err != nil {
			slog.Error("Sending notifications failed", "error", err)
			return
		}
		for _, sub := range list {
			if slices.Contains(sub.Kinds, n.Kind) && (n.Permission == "" || sub.Permissions.Has(n.Permission)) {
				core.Background.Go("Sending a notification failed", func() { s.deliver(ctx, &sub, n) })
			}
		}
	})
}

func (s *Service) deliver(ctx context.Context, sub *repository.Subscription, n Notification) {
	for try := 0; ; try++ {
		again, err := s.send(ctx, sub, n)
		if err == nil {
			return
		}
		if !again || try == len(retries) {
			slog.Warn("Sending a notification failed", "subscription_id", sub.ID, "error", err)
			return
		}
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(retries[try]):
		}
		if n.ExpiresAt != nil && time.Now().After(*n.ExpiresAt) {
			return
		}
	}
}

// send hands n to the push service of sub. again says that trying later may help. A
// subscription that the push service no longer knows is deleted.
func (s *Service) send(ctx context.Context, sub *repository.Subscription, n Notification) (again bool, err error) {
	keep := keepFor
	if n.ExpiresAt != nil {
		keep = max(time.Until(*n.ExpiresAt), 0)
	}
	out := message{Type: n.Kind, Title: n.Title, Body: n.Body, Path: n.Path, ExpiresAt: n.ExpiresAt}
	if n.ID != uuid.Nil {
		out.ID = &n.ID
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return false, err
	}
	urgency := webpush.UrgencyNormal
	if n.Kind == KindApproval || n.Kind == KindAgentWaiting {
		urgency = webpush.UrgencyHigh
	}
	res, err := webpush.SendNotificationWithContext(ctx, payload, &webpush.Subscription{Endpoint: sub.Endpoint, Keys: webpush.Keys{P256dh: sub.P256dh, Auth: sub.Auth}}, &webpush.Options{
		HTTPClient: s.client, Subscriber: s.publicURL, TTL: int(keep.Seconds()), Urgency: urgency, VAPIDPublicKey: s.public, VAPIDPrivateKey: s.privateKey})
	if err != nil {
		return true, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode/100 == 2 {
		return false, nil
	}
	if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone {
		if err := s.repo.Delete(ctx, sub.ID); err != nil {
			return false, err
		}
		return false, fmt.Errorf("the subscription has ended: %s", res.Status)
	}
	why, _ := io.ReadAll(io.LimitReader(res.Body, 300))
	return res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500, fmt.Errorf("the push service answered %s: %q", res.Status, why)
}
