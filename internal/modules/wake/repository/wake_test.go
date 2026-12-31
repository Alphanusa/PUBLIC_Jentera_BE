package repository

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/wake"
	auditrepo "github.com/alphanusa/public_jentera_be/internal/modules/audit/repository"
	connectionrepo "github.com/alphanusa/public_jentera_be/internal/modules/connection/repository"
	"github.com/alphanusa/public_jentera_be/internal/sqlite"
)

type owners struct{}

func (owners) Permissions(context.Context, uuid.UUID) (permission.Set, error) {
	return permission.All, nil
}

type fixture struct {
	*testing.T
	svc              *wake.Service
	connection, chat uuid.UUID
	stopped, revoked atomic.Bool
}

// setup uses a database of its own, because the service sends from another goroutine. The
// end-to-end tests run the same on PostgreSQL.
func setup(t *testing.T, local bool) *fixture {
	t.Helper()
	t.Parallel()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "jentera.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if pool, err := db.DB(); err == nil {
			_ = pool.Close()
		}
	})
	ctx := core.WithActor(t.Context(), core.Ref{ID: core.NewID(), Name: "Dana"})
	servers := func(context.Context, uuid.UUID) (string, error) { return "", core.ErrNotFound }
	connections := connection.New(connectionrepo.New(db), owners{}, servers, audit.New(auditrepo.New(db)), core.NewEvents())
	row, err := connections.Approve(ctx, "client", connection.App{Name: "ChatGPT"}, nil, "", connection.Access{AllServers: true, Capabilities: []string{connection.Terminal, connection.Agent}})
	if err != nil {
		t.Fatal(err)
	}
	grant, err := connections.Grant(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := connections.Register(ctx, grant, connection.Registration{Label: "Toko"})
	if err != nil {
		t.Fatal(err)
	}
	vault, err := core.NewVault("a secret key of the tests, 32 characters")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{T: t, connection: row.ID, chat: chat.ID}
	f.svc = wake.New(wake.Deps{Repo: New(db), Vault: vault, Stopped: f.stopped.Load, Local: local, Allowed: func(context.Context, uuid.UUID) error {
		if f.revoked.Load() {
			return core.ErrNotFound
		}
		return nil
	}})
	return f
}

func (f *fixture) add(object uuid.UUID, status string) time.Time {
	at := time.Now()
	f.svc.Add(f.Context(), wake.Notice{ConnectionID: f.connection, ChatID: f.chat, About: wake.Agent, ObjectID: object, Title: "agent", Status: status, CreatedAt: at})
	return at
}

func (f *fixture) take(wait string) (statuses string) {
	f.Helper()
	list, err := f.svc.Take(f.Context(), f.chat, wait, func(n *wake.Notice) (bool, error) { return n.Status != "over", nil })
	if err != nil {
		f.Fatal(err)
	}
	for _, n := range list {
		statuses += n.Status + " "
	}
	return strings.TrimSpace(statuses)
}

func TestNotices(t *testing.T) {
	f := setup(t, false)
	one, two := core.NewID(), core.NewID()
	f.add(one, "waiting_input")
	at := f.add(one, "idle") // replaces the first
	f.add(two, "over")
	if got := f.take("a"); got != "idle" {
		t.Errorf("the first wait got %q", got)
	}
	if again, other := f.take("a"), f.take("b"); again != "idle" || other != "" {
		t.Errorf("the same wait got %q, and another %q", again, other)
	}
	// A run is reported again when its numbers change, and that is no news.
	f.svc.Add(f.Context(), wake.Notice{ConnectionID: f.connection, ChatID: f.chat, About: wake.Agent, ObjectID: one, Title: "agent", Status: "idle", CreatedAt: at})
	if got := f.take("c"); got != "" {
		t.Errorf("the same state was told twice: %q", got)
	}
	f.add(one, "idle")
	if got := f.take("d"); got != "idle" {
		t.Errorf("the next turn: %q", got)
	}
}

// app is the end of a subscription, as ChatGPT has it.
type app struct {
	*httptest.Server
	got    chan *http.Request // with the body in its context
	answer atomic.Int32       // the status, or 0 for 200
	lies   atomic.Bool        // about the challenge
}

type bodyKey struct{}

func newApp(t *testing.T) *app {
	a := &app{got: make(chan *http.Request, 20)}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var message map[string]any
		_ = json.Unmarshal(body, &message)
		a.got <- r.WithContext(context.WithValue(context.Background(), bodyKey{}, string(body)))
		if message["type"] == "verification" {
			if a.lies.Load() {
				message["challenge"] = "x"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"challenge": message["challenge"]})
			return
		}
		if status := a.answer.Load(); status != 0 {
			w.WriteHeader(int(status))
		}
	}))
	t.Cleanup(a.Close)
	return a
}

// next returns the next request and checks that it is signed with exactly these secrets.
func (a *app) next(t *testing.T, within time.Duration, secrets ...string) (id string, message map[string]any) {
	t.Helper()
	select {
	case r := <-a.got:
		body := r.Context().Value(bodyKey{}).(string)
		id = r.Header.Get("webhook-id")
		var want []string
		for _, secret := range secrets {
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
			mac := hmac.New(sha256.New, raw)
			mac.Write([]byte(id + "." + r.Header.Get("webhook-timestamp") + "." + body))
			want = append(want, "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		}
		if got := r.Header.Get("webhook-signature"); got != strings.Join(want, " ") {
			t.Errorf("signature %q, want %q", got, want)
		}
		if err := json.Unmarshal([]byte(body), &message); err != nil {
			t.Error(err)
		}
		return id, message
	case <-time.After(within):
		t.Fatal("nothing was sent")
	}
	return "", nil
}

func (a *app) silent(t *testing.T, during time.Duration) {
	t.Helper()
	select {
	case r := <-a.got:
		t.Errorf("sent %s", r.Context().Value(bodyKey{}))
	case <-time.After(during):
	}
}

func secret() string {
	return "whsec_" + base64.StdEncoding.EncodeToString([]byte(core.RandomToken()))
}

func (f *fixture) subscribe(address, secret string) *wake.Subscription {
	f.Helper()
	sub, err := f.svc.Subscribe(f.Context(), f.connection, f.chat, address, secret, wake.DefaultTTL())
	if err != nil {
		f.Fatal(err)
	}
	return sub
}

const soon = 6 * time.Second // the grace and a little

func TestWebhook(t *testing.T) {
	f, a := setup(t, true), newApp(t)
	f.svc.Start(f.Context())
	first, second := secret(), secret()
	sub := f.subscribe(a.URL, first)
	if _, m := a.next(t, soon, first); m["type"] != "verification" {
		t.Errorf("the first request is %v", m)
	}
	// The same again needs no proof; a new secret does, and the old one signs for a while.
	if again := f.subscribe(a.URL, first); again.ID != sub.ID {
		t.Errorf("the id changed to %s", again.ID)
	}
	f.subscribe(a.URL, second)
	a.next(t, soon, second)

	a.answer.Store(503)
	session := core.NewID()
	f.add(session, "idle")
	id, m := a.next(t, soon, second, first)
	data := m["data"].(map[string]any)
	if m["eventId"] != id || m["name"] != wake.Event || data["session_id"] != session.String() || data["controller_id"] != f.chat.String() || data["status"] != "idle" {
		t.Errorf("sent %v", m)
	}
	a.answer.Store(0)
	if again, _ := a.next(t, 10*time.Second, second, first); again != id {
		t.Errorf("tried again as %s, not %s", again, id)
	}
	a.silent(t, time.Second)

	// A chat that takes the notice itself is not woken.
	f.add(session, "failed")
	if got := f.take("a"); got != "idle failed" && got != "failed" {
		t.Errorf("took %q", got)
	}
	a.silent(t, soon)
}

func TestWebhookEnds(t *testing.T) {
	f, a := setup(t, true), newApp(t)
	f.svc.Start(f.Context())
	key := secret()
	f.subscribe(a.URL, key)
	a.next(t, soon, key)

	a.answer.Store(http.StatusGone) // about this one, not about the subscription
	f.add(core.NewID(), "idle")
	a.next(t, soon, key)
	a.answer.Store(0)
	f.add(core.NewID(), "idle")
	a.next(t, soon, key)

	f.revoked.Store(true)
	f.add(core.NewID(), "idle")
	a.silent(t, soon)
	f.revoked.Store(false)

	if err := f.svc.Unsubscribe(f.Context(), f.connection, f.chat, a.URL); err != nil {
		t.Error(err)
	}
	if err := f.svc.Unsubscribe(f.Context(), f.connection, f.chat, a.URL); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("a second time: %v", err)
	}
	f.add(core.NewID(), "idle")
	a.silent(t, soon)
}

func TestSubscribeRefuses(t *testing.T) {
	f, a := setup(t, true), newApp(t)
	try := func(svc *wake.Service, address, secret string) error {
		_, err := svc.Subscribe(t.Context(), f.connection, f.chat, address, secret, nil)
		return err
	}
	reason := func(err error) string {
		var callback *wake.CallbackError
		if errors.As(err, &callback) {
			return callback.Reason
		}
		return ""
	}
	for _, bad := range []string{"", "whsec_", "whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 23)), "whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 65)), strings.TrimPrefix(secret(), "whsec_")} {
		if err := try(f.svc, a.URL, bad); !errors.Is(err, wake.ErrSecret) {
			t.Errorf("secret %q: %v", bad, err)
		}
	}
	a.lies.Store(true)
	if err := try(f.svc, a.URL, secret()); reason(err) != "challenge_failed" {
		t.Errorf("a wrong challenge: %v", err)
	}
	moved := httptest.NewServer(http.RedirectHandler(a.URL, http.StatusTemporaryRedirect))
	defer moved.Close()
	if err := try(f.svc, moved.URL, secret()); reason(err) != "http_3xx" {
		t.Errorf("a redirect: %v", err)
	}

	// Outside development only https, and nothing inside the network.
	inside := httptest.NewTLSServer(http.NotFoundHandler())
	defer inside.Close()
	real := wake.New(wake.Deps{Repo: f.svc.Repo, Vault: f.svc.Vault})
	if err := try(real, a.URL, secret()); !errors.Is(err, wake.ErrURL) {
		t.Errorf("http: %v", err)
	}
	if err := try(real, inside.URL, secret()); reason(err) != "connection_refused" {
		t.Errorf("an address inside the network: %v", err)
	}
}
