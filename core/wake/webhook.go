package wake

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
)

// Event is the name of the only MCP event of Jentera.
const Event = "work.ready"

const (
	sendTimeout = 10 * time.Second
	// overlap is how long the secret before a new one signs too.
	overlap = 10 * time.Minute
	// atOnce is how many deliveries are sent at the same time.
	atOnce = 20

	defaultTTL = 24 * time.Hour
	minTTL     = time.Minute
	maxTTL     = 30 * 24 * time.Hour
)

// retries are the waits after a failed attempt, for about a day. After the last one the
// notice is no longer sent; the chat still finds it when it asks.
var retries = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute, time.Hour, 3 * time.Hour, 8 * time.Hour, 12 * time.Hour}

// tellAfter is the failed attempt at which a person hears that the app cannot be reached.
const tellAfter = 5

// reminders are how long a chat has to do something after its app took a delivery. After
// the first it is sent once more, and after the last a person is told.
var reminders = []time.Duration{15 * time.Minute, time.Hour}

// Errors of a subscription that the app can do something about.
var (
	ErrURL    = errors.New("delivery.url must be a complete https address")
	ErrSecret = errors.New("delivery.secret must be whsec_ and the base64 of 24 to 64 bytes")
)

// CallbackError says why an address cannot be used, in one of the words of the
// specification: it must not tell what is behind the address.
type CallbackError struct{ Reason string }

func (e *CallbackError) Error() string { return "the callback address failed: " + e.Reason }

// SubscriptionID is the same for the same connection, address, and chat.
func SubscriptionID(connectionID, chatID uuid.UUID, address string) string {
	sum := sha256.Sum256([]byte(connectionID.String() + "\n" + Event + "\n" + chatID.String() + "\n" + address))
	return "sub_" + hex.EncodeToString(sum[:16])
}

// TTL is how long a subscription lasts: nil for one without an end.
func TTL(asked time.Duration) *time.Duration {
	granted := min(max(asked, minTTL), maxTTL)
	return &granted
}

// DefaultTTL is for an app that did not ask for a time.
func DefaultTTL() *time.Duration { return TTL(defaultTTL) }

func label(id string) string { return "webhook secret " + id }

func key(secret string) ([]byte, error) {
	encoded, found := strings.CutPrefix(secret, "whsec_")
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if !found || err != nil || len(raw) < 24 || len(raw) > 64 {
		return nil, ErrSecret
	}
	return raw, nil
}

// Subscribe sends the notices of a chat to address from now on, or renews the subscription
// that is there. A new address has to prove first that it wants them. One that did is not
// asked again, also not with a new secret: a renewal that fails ends the subscription in
// the app.
func (s *Service) Subscribe(ctx context.Context, connectionID, chatID uuid.UUID, address, secret string, ttl *time.Duration) (*Subscription, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || len(address) > 2000 || u.Scheme != "https" && (!s.Local || u.Scheme != "http") {
		return nil, ErrURL
	}
	raw, err := key(secret)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	sub := &Subscription{ID: SubscriptionID(connectionID, chatID, address), ConnectionID: connectionID, ChatID: chatID, URL: address, CreatedAt: now}
	known, isNew := false, true
	old, err := s.Repo.Subscription(ctx, sub.ID)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return nil, err
	}
	if err == nil && !old.expired(now) {
		isNew = false
		before, err := s.Vault.Open(label(old.ID), old.Secret)
		if err != nil {
			return nil, err
		}
		if known = subtle.ConstantTimeCompare(before, raw) == 1; !known {
			until := now.Add(overlap)
			old.OldSecret, old.OldSecretUntil = old.Secret, &until
		}
		sub = old
	}
	if isNew {
		if err := s.verify(ctx, sub, raw); err != nil {
			return nil, err
		}
	}
	if !known {
		sub.Secret = s.Vault.Seal(label(sub.ID), raw)
	}
	sub.ExpiresAt = nil
	if ttl != nil {
		until := now.Add(*ttl)
		sub.ExpiresAt = &until
	}
	if err := s.Repo.SaveSubscription(ctx, sub, isNew); err != nil {
		return nil, err
	}
	slog.Info("An app subscribed a chat", "subscription_id", sub.ID, "chat_id", chatID, "renewed", !isNew, "new_secret", !known, "expires_at", sub.ExpiresAt)
	s.news()
	return sub, nil
}

// Unsubscribe ends a subscription, or returns core.ErrNotFound.
func (s *Service) Unsubscribe(ctx context.Context, connectionID, chatID uuid.UUID, address string) error {
	id := SubscriptionID(connectionID, chatID, address)
	err := s.Repo.DeleteSubscription(ctx, id)
	slog.Info("An app ended the subscription of a chat", "subscription_id", id, "chat_id", chatID, "was_there", err == nil)
	return err
}

// verify asks the address to repeat a random text, so that nobody can make Jentera send
// notices to somebody who does not want them.
func (s *Service) verify(ctx context.Context, sub *Subscription, key []byte) error {
	challenge := core.RandomToken()
	body, err := json.Marshal(map[string]string{"type": "verification", "challenge": challenge})
	if err != nil {
		return err
	}
	res, err := s.post(ctx, sub, "msg_verification_"+core.RandomToken(), body, key)
	if err != nil {
		return &CallbackError{reason(err)}
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode/100 != 2 {
		return &CallbackError{status(res)}
	}
	var answer struct {
		Challenge string `json:"challenge"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&answer) != nil || subtle.ConstantTimeCompare([]byte(answer.Challenge), []byte(challenge)) != 1 {
		return &CallbackError{"challenge_failed"}
	}
	return nil
}

func status(res *http.Response) string { return fmt.Sprintf("http_%dxx", res.StatusCode/100) }

func reason(err error) string {
	var slow net.Error
	var certificate *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	switch {
	case errors.As(err, &slow) && slow.Timeout():
		return "timeout"
	case errors.As(err, &certificate), errors.As(err, &record):
		return "tls_error"
	}
	return "connection_refused"
}

// post sends body, signed as Standard Webhooks says, once with every key.
func (s *Service) post(ctx context.Context, sub *Subscription, id string, body []byte, keys ...[]byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	at := strconv.FormatInt(time.Now().Unix(), 10)
	signatures := make([]string, len(keys))
	for i, key := range keys {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(id + "." + at + "."))
		mac.Write(body)
		signatures[i] = "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Jentera")
	req.Header.Set("webhook-id", id)
	req.Header.Set("webhook-timestamp", at)
	req.Header.Set("webhook-signature", strings.Join(signatures, " "))
	req.Header.Set("X-MCP-Subscription-Id", sub.ID)
	return s.client.Do(req)
}

// Data is what an app hears of a notice. The rest it asks for with its own access.
type Data struct {
	ControllerID uuid.UUID  `json:"controller_id"`
	About        string     `json:"about"`
	Status       string     `json:"status"`
	Title        string     `json:"title"`
	TaskListID   *uuid.UUID `json:"task_list_id,omitempty"`
	TaskID       *uuid.UUID `json:"task_id,omitempty"`
	SessionID    *uuid.UUID `json:"session_id,omitempty"`
	WhatNext     string     `json:"what_next"`
	Again        bool       `json:"told_before,omitempty"`
}

// Data returns what is known of the notice.
func (n *Notice) Data(next string) Data {
	d := Data{ControllerID: n.ChatID, About: n.About, Status: n.Status, Title: n.Title, WhatNext: next, Again: n.Again}
	switch n.About {
	case TaskList:
		d.TaskListID = &n.ObjectID
	case Task:
		d.TaskID, d.TaskListID = &n.ObjectID, n.ListID
	case Agent:
		d.SessionID = &n.ObjectID
	}
	return d
}

// deliver sends what is due, and returns when to look again.
func (s *Service) deliver(ctx context.Context) time.Duration {
	if s.Stopped() {
		return lookEvery
	}
	list, err := s.Repo.Deliveries(ctx, atOnce)
	if err != nil {
		slog.Error("Looking for notices to send failed", "error", err)
		return lookEvery
	}
	var sending sync.WaitGroup
	next := lookEvery
	for i := range list {
		d := &list[i]
		if left := time.Until(d.NextAt); left > 0 {
			next = min(next, left)
			break
		}
		next = 0 // there may be more
		sending.Go(func() {
			if err := s.attempt(ctx, d); err != nil {
				slog.Error("Sending a notice failed", "delivery_id", d.ID, "error", err)
				// Not at once again.
				d.NextAt = time.Now().Add(lookEvery)
				if err := s.Repo.SaveDelivery(ctx, d); err != nil {
					slog.Error("Storing a delivery failed", "delivery_id", d.ID, "error", err)
				}
			}
		})
	}
	sending.Wait()
	return next
}

// attempt sends one delivery and stores how that went.
func (s *Service) attempt(ctx context.Context, d *Delivery) error {
	n, err := s.Repo.Notice(ctx, d.NoticeID)
	if errors.Is(err, core.ErrNotFound) {
		return nil // replaced by a newer one, and the delivery with it
	}
	if err != nil {
		return err
	}
	sub, err := s.Repo.Subscription(ctx, d.SubscriptionID)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	now := time.Now()
	if s.Allowed(ctx, sub.ConnectionID) != nil {
		return s.Repo.DeleteDelivery(ctx, d.ID)
	}
	if current, err := s.Current(ctx, n); err != nil {
		return err
	} else if !current {
		return s.Repo.End(ctx, n.ID)
	}
	if sub.expired(now) || d.Accepted >= len(reminders) {
		return s.giveUp(ctx, n, d)
	}
	raw, err := s.Vault.Open(label(sub.ID), sub.Secret)
	if err != nil {
		return err
	}
	keys := [][]byte{raw}
	if sub.OldSecretUntil != nil && now.Before(*sub.OldSecretUntil) {
		if raw, err = s.Vault.Open(label(sub.ID), sub.OldSecret); err != nil {
			return err
		}
		keys = append(keys, raw)
	}
	id := "evt_" + d.ID.String()
	if d.Accepted > 0 { // the app drops an event that it had already
		id += "_" + strconv.Itoa(d.Accepted+1)
	}
	body, err := json.Marshal(map[string]any{"eventId": id, "name": Event, "timestamp": n.CreatedAt.UTC().Format(time.RFC3339Nano), "cursor": nil,
		"data": n.Data("Call wait_for_work with this controller_id. It returns everything that is ready and says what each asks of you. Keep this subscription active: more events may follow.")})
	if err != nil {
		return err
	}

	problem, again := "", true
	res, err := s.post(ctx, sub, id, body, keys...)
	if err != nil {
		if ctx.Err() != nil {
			return nil // Jentera stops; the next start sends it
		}
		problem = reason(err)
	} else {
		_ = res.Body.Close()
		if res.StatusCode/100 != 2 {
			problem = status(res)
			again = res.StatusCode != http.StatusGone && res.StatusCode != http.StatusRequestEntityTooLarge
		}
	}
	if problem == "" {
		if err := s.Repo.Sent(ctx, sub.ID, nil, &now); err != nil {
			return err
		}
		s.log(ctx, n.ID, Sent, "")
		d.NextAt = time.Now().Add(reminders[d.Accepted])
		d.Accepted++
		d.Attempts = 0
		return s.Repo.SaveDelivery(ctx, d)
	}
	slog.Warn("An app did not take a notice", "subscription_id", sub.ID, "problem", problem, "attempt", d.Attempts+1)
	if err := s.Repo.Sent(ctx, sub.ID, &problem, sub.DeliveredAt); err != nil {
		return err
	}
	s.log(ctx, n.ID, NotSent, problem)
	if !again || d.Attempts >= len(retries) {
		return s.giveUp(ctx, n, d)
	}
	d.NextAt = time.Now().Add(retries[d.Attempts])
	d.Attempts++
	if d.Attempts == tellAfter {
		s.tell(ctx, n)
	}
	return s.Repo.SaveDelivery(ctx, d)
}
