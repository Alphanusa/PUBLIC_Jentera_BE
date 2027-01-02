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
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/wake"
	"github.com/alphanusa/public_jentera_be/internal/common/pgtest"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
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
	repo             *Repository
	connection, chat uuid.UUID
	register         func(label string) uuid.UUID
	stopped, revoked atomic.Bool
	lost             atomic.Pointer[[]wake.Notice] // what Ready returns
	unheard          chan wake.Notice
}

// setup uses a database of its own, because the service sends from another goroutine. The
// end-to-end tests run the same on PostgreSQL.
func setup(t *testing.T, local bool) *fixture {
	t.Helper()
	t.Parallel()
	return setupOn(t, openSQLite(t), local)
}

// both runs a test that needs no sending on both databases.
func both(t *testing.T, test func(f *fixture)) {
	t.Run("sqlite", func(t *testing.T) { test(setupOn(t, openSQLite(t), false)) })
	t.Run("postgres", func(t *testing.T) { test(setupOn(t, pgtest.DB(t), false)) })
}

func openSQLite(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "jentera.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if pool, err := db.DB(); err == nil {
			_ = pool.Close()
		}
	})
	return db
}

func setupOn(t *testing.T, db *gorm.DB, local bool) *fixture {
	t.Helper()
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
	register := func(label string) uuid.UUID {
		chat, err := connections.Register(ctx, grant, connection.Registration{Label: label})
		if err != nil {
			t.Fatal(err)
		}
		return chat.ID
	}
	vault, err := core.NewVault("a secret key of the tests, 32 characters")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{T: t, repo: New(db), connection: row.ID, chat: register("Toko"), register: register, unheard: make(chan wake.Notice, 10)}
	f.svc = wake.New(wake.Deps{Repo: f.repo, Vault: vault, Stopped: f.stopped.Load, Local: local,
		Allowed: func(context.Context, uuid.UUID) error {
			if f.revoked.Load() {
				return core.ErrNotFound
			}
			return nil
		},
		Current: func(_ context.Context, n *wake.Notice) (bool, error) { return n.Status != "over", nil },
		Ready: func(context.Context, time.Time) ([]wake.Notice, error) {
			if list := f.lost.Load(); list != nil {
				return *list, nil
			}
			return nil, nil
		},
		Unheard: func(_ context.Context, n *wake.Notice) { f.unheard <- *n }})
	return f
}

func (f *fixture) add(object uuid.UUID, status string) time.Time {
	at := time.Now()
	f.svc.Add(f.Context(), wake.Notice{ConnectionID: f.connection, ChatID: f.chat, About: wake.Agent, ObjectID: object, Title: "agent", Status: status, CreatedAt: at})
	return at
}

func (f *fixture) take(wait string) string { return f.takeFor(f.chat, wait) }

// takeFor is a wait of a chat that begins now.
func (f *fixture) takeFor(chat uuid.UUID, wait string) (statuses string) {
	f.Helper()
	list, err := f.svc.Take(f.Context(), chat, wait, time.Now())
	if err != nil {
		f.Fatal(err)
	}
	for _, n := range list {
		if statuses += n.Status; n.Again {
			statuses += "(again)"
		}
		statuses += " "
	}
	return strings.TrimSpace(statuses)
}

// history returns what people see of the notices: their state and events, the newest first.
func (f *fixture) history() (lines []string) {
	f.Helper()
	page, err := f.repo.Page(f.Context(), f.connection, &types.PaginationQuery{})
	if err != nil {
		f.Fatal(err)
	}
	for _, n := range page.Items {
		entries, err := f.repo.History(f.Context(), []uuid.UUID{n.ID})
		if err != nil {
			f.Fatal(err)
		}
		line := n.ChatLabel + " " + n.Status + ":"
		for _, e := range entries {
			line += " " + strings.TrimSpace(e.Event+" "+e.Detail)
		}
		lines = append(lines, line)
	}
	return lines
}

func (f *fixture) wantHistory(want ...string) {
	f.Helper()
	if got := f.history(); !slices.Equal(got, want) {
		f.Errorf("the history is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestNotices(t *testing.T) {
	both(t, func(f *fixture) {
		one, two := core.NewID(), core.NewID()
		f.add(one, "waiting_input")
		at := f.add(one, "idle") // replaces the first
		f.add(two, "over")
		before := time.Now()
		if got := f.take("a"); got != "idle" {
			f.Errorf("the first wait got %q", got)
		}
		if again := f.take("a"); again != "idle" {
			f.Errorf("the same wait got %q", again)
		}
		// One that began before the answer was not made because the answer got lost.
		if list, err := f.svc.Take(f.Context(), f.chat, "b", before); err != nil || len(list) != 0 {
			f.Errorf("a wait at the same time got %v, %v", list, err)
		}
		if got := f.take("c"); got != "idle(again)" {
			f.Errorf("after an answer that may be lost: %q", got)
		}
		if got := f.take("d"); got != "" {
			f.Errorf("told a third time: %q", got)
		}
		// A run is reported again when its numbers change, and that is no news.
		f.svc.Add(f.Context(), wake.Notice{ConnectionID: f.connection, ChatID: f.chat, About: wake.Agent, ObjectID: one, Title: "agent", Status: "idle", CreatedAt: at})
		if got := f.take("e"); got != "" {
			f.Errorf("the same state was told twice: %q", got)
		}
		f.add(one, "idle")
		if got := f.take("f"); got != "idle" {
			f.Errorf("the next turn: %q", got)
		}
		f.svc.Confirm(f.Context(), f.chat) // it did something else
		if got := f.take("g"); got != "" {
			f.Errorf("told again although the chat went on: %q", got)
		}
		f.wantHistory("Toko idle: taken", "Toko over:", "Toko idle: taken taken_again", "Toko waiting_input: over")
	})
}

func TestMove(t *testing.T) {
	both(t, func(f *fixture) {
		one, two, three := core.NewID(), core.NewID(), core.NewID()
		next := f.register("Toko lanjutan")
		f.add(one, "idle")
		f.svc.Move(f.Context(), one, f.connection, next)
		if old, now := f.take("a"), f.takeFor(next, "b"); old != "" || now != "idle" {
			f.Errorf("after the handover the old chat got %q, and the new one %q", old, now)
		}
		f.svc.Confirm(f.Context(), next)

		// The new chat takes everything: what nobody has seen, and what may not have arrived.
		f.add(two, "failed")
		f.take("c")
		f.add(three, "idle")
		if err := f.svc.MoveAll(f.Context(), f.chat, f.connection, next); err != nil {
			f.Fatal(err)
		}
		if old, now := f.take("d"), f.takeFor(next, "e"); old != "" || now != "failed idle" {
			f.Errorf("after all was handed over the old chat got %q, and the new one %q", old, now)
		}
		f.wantHistory("Toko lanjutan idle: moved Toko taken", "Toko lanjutan failed: taken moved Toko taken", "Toko lanjutan idle: moved Toko taken")

		f.svc.Confirm(f.Context(), next)

		// The work went to another chat at the moment of the notice.
		four := core.NewID()
		at := f.add(four, "idle")
		f.svc.Add(f.Context(), wake.Notice{ConnectionID: f.connection, ChatID: next, About: wake.Agent, ObjectID: four, Title: "agent", Status: "idle", CreatedAt: at})
		if old, now := f.take("f"), f.takeFor(next, "g"); old != "" || now != "idle" {
			f.Errorf("a late handover: the old chat got %q, and the new one %q", old, now)
		}
	})
}

// due makes everything due that waits to be sent, after the app took it this often.
func (f *fixture) due(accepted int) {
	f.Helper()
	eventually(f.T, func() bool {
		list, err := f.repo.Deliveries(f.Context(), 1)
		return err == nil && len(list) == 1 && list[0].Accepted == accepted
	})
	list, err := f.repo.Deliveries(f.Context(), 100)
	if err != nil {
		f.Fatal(err)
	}
	for _, d := range list {
		d.NextAt = time.Now().Add(-time.Second)
		if err := f.repo.SaveDelivery(f.Context(), &d); err != nil {
			f.Fatal(err)
		}
	}
	f.svc.Move(f.Context(), core.NewID(), f.connection, f.chat) // nothing, but the service looks
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for until := time.Now().Add(soon); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("it did not happen in time")
		}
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
	// A renewal needs no proof again, also not with a new secret: an app that is asked and
	// does not answer would lose its subscription. The old secret signs for a while.
	a.lies.Store(true)
	if again := f.subscribe(a.URL, first); again.ID != sub.ID {
		t.Errorf("the id changed to %s", again.ID)
	}
	f.subscribe(a.URL, second)
	a.silent(t, 100*time.Millisecond)
	a.lies.Store(false)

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
	if got := f.take("a"); got != "failed" {
		t.Errorf("took %q", got)
	}
	a.silent(t, soon)
}

// TestSubscribeAgain has an app that stops its subscription and starts it again while a
// notice waits, as ChatGPT does when a task is paused and resumed.
func TestSubscribeAgain(t *testing.T) {
	f, a := setup(t, true), newApp(t)
	f.svc.Start(f.Context())
	key := secret()
	f.subscribe(a.URL, key)
	a.next(t, soon, key)
	lapsed := func(want bool) {
		t.Helper()
		got, err := f.repo.Lapsed(t.Context(), f.chat, time.Now())
		// The service stores that the app took the event just after the app answered.
		for end := time.Now().Add(soon); err == nil && got != want && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			got, err = f.repo.Lapsed(t.Context(), f.chat, time.Now())
		}
		if err != nil || got != want {
			t.Errorf("lapsed = %v %v, want %v", got, err, want)
		}
	}
	f.add(core.NewID(), "idle")
	a.next(t, soon, key)
	lapsed(false)
	if err := f.svc.Unsubscribe(f.Context(), f.connection, f.chat, a.URL); err != nil {
		t.Fatal(err)
	}
	lapsed(true)
	f.take("a")
	f.add(core.NewID(), "idle")
	a.silent(t, soon)
	f.subscribe(a.URL, key)
	lapsed(false)
	if _, m := a.next(t, soon, key); m["type"] != "verification" {
		t.Errorf("the first request is %v", m)
	}
	// The app first has to get the answer to its subscription.
	a.silent(t, 3*time.Second)
	if _, m := a.next(t, soon, key); m["name"] != wake.Event {
		t.Errorf("sent %v", m)
	}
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

// TestReminder has an app that takes the events, and a chat that does nothing with them.
func TestReminder(t *testing.T) {
	f, a := setup(t, true), newApp(t)
	key := secret()
	f.add(core.NewID(), "idle") // before the chat subscribes
	f.subscribe(a.URL, key)
	a.next(t, soon, key)
	f.svc.Start(f.Context())
	first, _ := a.next(t, soon, key)
	f.due(1)
	if again, _ := a.next(t, soon, key); again == first || !strings.HasPrefix(again, first) {
		t.Errorf("sent again as %s after %s", again, first)
	}
	select {
	case n := <-f.unheard:
		t.Errorf("a person heard too early of %v", n)
	default:
	}
	f.due(2)
	select {
	case n := <-f.unheard:
		if n.ChatID != f.chat {
			t.Errorf("a person heard of %v", n)
		}
	case <-time.After(soon):
		t.Error("nobody heard of it")
	}
	a.silent(t, time.Second)
	if got := f.take("a"); got != "idle" {
		t.Errorf("the chat can no longer ask for it: %q", got)
	}

	// A chat that does something has woken up.
	f.add(core.NewID(), "idle")
	a.next(t, soon, key)
	eventually(t, func() bool {
		list, err := f.repo.Deliveries(t.Context(), 1)
		return err == nil && len(list) == 1 && list[0].Accepted == 1
	})
	f.svc.Confirm(t.Context(), f.chat)
	if list, err := f.repo.Deliveries(t.Context(), 1); err != nil || len(list) != 0 {
		t.Errorf("still to send: %v %v", list, err)
	}
}

// TestLost has notices that were not stored when it happened.
func TestLost(t *testing.T) {
	f := setup(t, false)
	known, lost := core.NewID(), core.NewID()
	at := f.add(known, "idle")
	n := wake.Notice{ConnectionID: f.connection, ChatID: f.chat, About: wake.Agent, ObjectID: known, Title: "agent", Status: "idle", CreatedAt: at}
	other, over := n, n
	other.ObjectID, other.Status, over.ObjectID, over.Status = lost, "failed", core.NewID(), "over"
	f.lost.Store(&[]wake.Notice{n, other, over})
	f.svc.Start(t.Context())
	eventually(t, func() bool { return len(f.history()) > 1 })
	if got := f.take("a"); got != "idle failed" && got != "failed idle" {
		t.Errorf("the chat got %q", got)
	}
}
