package repository

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common/pgtest"
	auditrepo "github.com/alphanusa/public_jentera_be/internal/modules/audit/repository"
)

type owners map[uuid.UUID]permission.Set

func (o owners) Permissions(_ context.Context, id uuid.UUID) (permission.Set, error) {
	return o[id], nil
}

type fixture struct {
	*testing.T
	svc    *connection.Service
	owners owners
	server core.Ref
	user   core.Ref
	ctx    context.Context
}

func setup(t *testing.T) *fixture {
	db := pgtest.DB(t)
	f := &fixture{T: t, owners: owners{}, server: core.Ref{ID: core.NewID(), Name: "dev-1"}, user: core.Ref{ID: core.NewID(), Name: "Dana"}}
	f.owners[f.user.ID] = permission.All
	f.ctx = core.WithActor(context.Background(), f.user)
	servers := func(_ context.Context, id uuid.UUID) (string, error) {
		if id != f.server.ID {
			return "", core.ErrNotFound
		}
		return f.server.Name, nil
	}
	f.svc = connection.New(New(db), f.owners, servers, audit.New(auditrepo.New(db)), core.NewEvents())
	return f
}

func (f *fixture) connect(app connection.App, access connection.Access) *connection.Grant {
	f.Helper()
	row, err := f.svc.Approve(f.ctx, "client", app, nil, "", access)
	f.must(err)
	return f.grant(row.ID)
}

func (f *fixture) grant(id uuid.UUID) *connection.Grant {
	f.Helper()
	g, err := f.svc.Grant(f.ctx, id)
	f.must(err)
	return g
}

func (f *fixture) must(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

func (f *fixture) chat(g *connection.Grant, project, label string) *connection.ChatRecord {
	f.Helper()
	chat, err := f.svc.Register(f.ctx, g, connection.Registration{Label: label, Project: project})
	f.must(err)
	return chat
}

func ptr[T any](v T) *T { return &v }

func TestReferences(t *testing.T) {
	f := setup(t)
	g := f.connect(connection.App{Name: "Claude", Host: core.NewID().String()}, connection.Access{})
	chat, loose := f.chat(g, "Toko", "Buat login"), f.chat(g, "", "Coba-coba")
	of := func(chat *connection.ChatRecord) []connection.Reference {
		t.Helper()
		got, err := f.svc.References(f.ctx, chat.ID)
		f.must(err)
		return got
	}
	set := func(list ...connection.Reference) error {
		_, err := f.svc.UpdateProject(f.ctx, *chat.ProjectID, connection.ProjectChange{References: &list})
		return err
	}
	if p, err := f.svc.Project(f.ctx, *chat.ProjectID); err != nil || p.References == nil || len(p.References) != 0 {
		t.Errorf("a new project: %+v %v", p, err)
	}

	f.must(set(connection.Reference{Name: " Repo \n toko ", URL: " https://github.com/a/toko "}))
	want := []connection.Reference{{Name: "Repo toko", URL: "https://github.com/a/toko"}}
	if got := of(chat); !slices.Equal(got, want) {
		t.Errorf("references of the chat = %v", got)
	}
	if got := of(loose); len(got) != 0 {
		t.Errorf("references of a chat without a project = %v", got)
	}

	// Neither a new name nor another chat of the project changes them.
	p, err := f.svc.UpdateProject(f.ctx, *chat.ProjectID, connection.ProjectChange{Name: ptr("Toko Baru")})
	f.must(err)
	if p.Name != "Toko Baru" || !slices.Equal(p.References, want) {
		t.Errorf("after the new name: %+v", p)
	}
	if got := of(f.chat(g, "Toko", "Buat logout")); !slices.Equal(got, want) {
		t.Errorf("references of another chat = %v", got)
	}

	for _, wrong := range []connection.Reference{{Name: "", URL: "https://a.test"}, {Name: "a\x00", URL: "https://a.test"}, {Name: strings.Repeat("a", 101), URL: "https://a.test"},
		{Name: "a", URL: ""}, {Name: "a", URL: "git@github.com:a/b.git"}, {Name: "a", URL: "javascript:alert(1)"}, {Name: "a", URL: "https://"}, {Name: "a", URL: "https://a.test/b c"},
		{Name: "a", URL: "https://a.test/b\nc"}, {Name: "a", URL: "https://user:rahasia@a.test"}, {Name: "a", URL: "https://a.test/" + strings.Repeat("a", 500)}} {
		if err := set(wrong); core.ErrorCode(err) != "validation_error" {
			t.Errorf("%q: %v", wrong, err)
		}
	}
	if err := set(make([]connection.Reference, 21)...); core.ErrorCode(err) != "validation_error" {
		t.Errorf("too many: %v", err)
	}
	if got := of(chat); !slices.Equal(got, want) {
		t.Errorf("a refused change was stored: %v", got)
	}
	f.must(set())
	if got := of(chat); len(got) != 0 {
		t.Errorf("after removing all: %v", got)
	}
}

func TestChats(t *testing.T) {
	f := setup(t)
	app := connection.App{Name: "Claude", Host: core.NewID().String()} // the projects of another test are not ours
	g, other := f.connect(app, connection.Access{}), f.connect(app, connection.Access{})

	first := f.chat(g, "Jentera", "Buat login")
	if first.ProjectName == nil || *first.ProjectName != "Jentera" || first.ConnectionLabel != "Claude" {
		t.Fatalf("%+v", first)
	}
	if again := f.chat(g, "Jentera", "Buat login"); again.ID != first.ID {
		t.Error("the same chat was registered twice")
	}
	second := f.chat(other, "Jentera", "Buat login")
	if second.ID == first.ID || *second.ProjectID != *first.ProjectID {
		t.Error("two accounts of an app share a project, and not a chat")
	}
	if _, err := f.svc.Chat(f.ctx, other, first.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("a chat of another connection: %v", err)
	}
	if _, err := f.svc.Register(f.ctx, other, connection.Registration{ID: &first.ID}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("taking a chat of another connection: %v", err)
	}

	// What a user corrected stays when the chat registers again.
	_, err := f.svc.UpdateProject(f.ctx, *first.ProjectID, connection.ProjectChange{Name: ptr("Jentera BE")})
	f.must(err)
	_, err = f.svc.UpdateChat(f.ctx, first.ID, connection.ChatChange{Label: ptr("Login")})
	f.must(err)
	if again := f.chat(g, "Jentera", "Buat login"); again.ID != first.ID || again.Label != "Login" || *again.ProjectName != "Jentera BE" {
		t.Errorf("the correction is gone: %+v", again)
	}
	var none *uuid.UUID
	_, err = f.svc.UpdateChat(f.ctx, first.ID, connection.ChatChange{ProjectID: &none})
	f.must(err)
	if again := f.chat(g, "Jentera", "Buat login"); again.ProjectID != nil {
		t.Error("the chat went back to its project")
	}

	// A chat without a project gets one later, once, and works in its folder from then on.
	loose := f.chat(g, "", "Coba-coba")
	if folder := loose.WorkFolder(); !strings.HasPrefix(folder, "_tanpa-project/") || !strings.HasSuffix(folder, "-coba-coba") {
		t.Errorf("work folder = %s", folder)
	}
	join := func(chat *connection.ChatRecord, project string) (*connection.ChatRecord, error) {
		return f.svc.Register(f.ctx, g, connection.Registration{ID: &chat.ID, Project: project})
	}
	joined, err := join(loose, "Jentera")
	f.must(err)
	if joined.ID != loose.ID || *joined.ProjectID != *second.ProjectID || joined.WorkFolder() != "jentera" {
		t.Errorf("after joining: %+v", joined)
	}
	if again, err := join(loose, "Lain"); err != nil || *again.ProjectID != *second.ProjectID {
		t.Errorf("the project changed: %+v %v", again, err)
	}
	if again := f.chat(g, "Jentera", "Coba-coba"); again.ID != loose.ID {
		t.Error("the chat is not found by its new project")
	}
	if again, err := join(first, "Jentera"); err != nil || again.ProjectID != nil {
		t.Errorf("the chat went back to its project: %+v %v", again, err)
	}

	p, err := f.svc.Project(f.ctx, *second.ProjectID)
	f.must(err)
	if p.Name != "Jentera BE" || p.OriginalName != "Jentera" || len(p.Chats) != 2 {
		t.Errorf("%+v", p)
	}
	if _, err := f.svc.UpdateProject(f.ctx, core.NewID(), connection.ProjectChange{Name: ptr("x")}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("an unknown project: %v", err)
	}
	c, err := f.svc.Get(f.ctx, connection.Viewer{ID: f.user.ID}, g.Connection.ID)
	f.must(err)
	if c.Chats != 2 || c.Status != "active" {
		t.Errorf("%+v", c)
	}
	// The last step, because a refused change ends the transaction of the test.
	if _, err := join(f.chat(g, "", "Coba-coba"), "Jentera"); core.ErrorCode(err) != "chat_exists" {
		t.Errorf("two chats with one name: %v", err)
	}
}

func TestAccessRequests(t *testing.T) {
	f := setup(t)
	app := connection.App{Name: "Codex"}
	g := f.connect(app, connection.Access{Folders: []string{"/srv/app"}, Capabilities: []string{connection.Files}})
	chat := f.chat(g, "", "Tugas")
	ref := &core.Ref{ID: chat.ID, Name: chat.Label}
	viewer := connection.Viewer{ID: f.user.ID}
	ask := func(kind string, object *core.Ref, folder *string) *connection.AccessRequest {
		t.Helper()
		r, err := f.svc.RequestAccess(f.ctx, g, ref, connection.Ask{Kind: kind, Object: object, Folder: folder, Reason: "butuh"})
		f.must(err)
		return r
	}

	told := []uuid.UUID{}
	f.svc.OnAsked(func(_ context.Context, ownerID uuid.UUID, r *connection.AccessRequest) {
		if ownerID != f.user.ID || r.Chat == nil || r.Chat.Name != "Tugas" {
			t.Errorf("%v was told about %+v", ownerID, r)
		}
		told = append(told, r.ID)
	})
	server := ask(connection.KindServer, &f.server, nil)
	if again := ask(connection.KindServer, &f.server, nil); again.ID != server.ID {
		t.Error("the same request twice")
	}
	if !slices.Equal(told, []uuid.UUID{server.ID}) {
		t.Errorf("told about %v", told)
	}
	f.svc.OnAsked(nil)
	folder := ask(connection.KindFolder, nil, ptr("/srv/other"))
	session := core.Ref{ID: core.NewID(), Name: "milik chat lain"}
	opened := ask(connection.KindSession, &session, nil)
	held := ask(connection.KindHandover, &session, nil)

	eve := connection.Viewer{ID: core.NewID()}
	if list, err := f.svc.AccessRequests(f.ctx, eve); err != nil || len(list) != 0 {
		t.Errorf("another user sees %v %v", list, err)
	}
	if _, err := f.svc.Decide(f.ctx, eve, server.ID, true, false); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("another user decides: %v", err)
	}
	if g.Server(f.server.ID) {
		t.Error("a request is not an answer")
	}
	for _, id := range []uuid.UUID{server.ID, folder.ID, opened.ID} {
		if _, err := f.svc.Decide(f.ctx, viewer, id, true, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.svc.Decide(f.ctx, viewer, server.ID, false, false); core.ErrorCode(err) != "already_decided" {
		t.Errorf("a second answer: %v", err)
	}
	g = f.grant(g.Connection.ID)
	if !g.Server(f.server.ID) || len(g.Connection.Access.Folders) != 2 {
		t.Errorf("the access did not grow: %+v", g.Connection.Access)
	}
	if ok, err := f.svc.Granted(f.ctx, g, connection.KindSession, session.ID); err != nil || !ok {
		t.Errorf("granted %v %v", ok, err)
	}
	if ok, _ := f.svc.Granted(f.ctx, g, connection.KindTaskList, session.ID); ok {
		t.Error("a session opens no task list")
	}

	// A handover that fails stays open.
	failure := errors.New("session is over")
	var got uuid.UUID
	f.svc.OnHandover(func(_ context.Context, _, chatID uuid.UUID) error { got = chatID; return failure })
	if _, err := f.svc.Decide(f.ctx, viewer, held.ID, true, false); !errors.Is(err, failure) || got != chat.ID {
		t.Errorf("handover: %v to %v", err, got)
	}
	failure = nil
	r, err := f.svc.Decide(f.ctx, viewer, held.ID, true, false)
	f.must(err)
	if r.Status != connection.StatusApproved || r.Session == nil || r.DecidedBy.Name != "Dana" {
		t.Errorf("%+v", r)
	}

	// Denied is an answer, and does not open anything.
	denied := ask(connection.KindTaskList, &session, nil)
	_, err = f.svc.Decide(f.ctx, viewer, denied.ID, false, false)
	f.must(err)
	if r, err := f.svc.AccessStatus(f.ctx, g, denied.ID); err != nil || r.Status != connection.StatusDenied {
		t.Errorf("%+v %v", r, err)
	}
	if ok, _ := f.svc.Granted(f.ctx, g, connection.KindTaskList, session.ID); ok {
		t.Error("a denied request opened something")
	}
	other := f.connect(app, connection.Access{})
	if _, err := f.svc.AccessStatus(f.ctx, other, denied.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("a request of another connection: %v", err)
	}
	for range 30 {
		_, err = f.svc.RequestAccess(f.ctx, other, nil, connection.Ask{Kind: connection.KindFolder, Folder: ptr("/" + core.NewID().String()), Reason: "x"})
	}
	if core.ErrorCode(err) != "too_many_requests" {
		t.Errorf("a loop of requests: %v", err)
	}
}

// TestAccountApproval gives one use of an AI account at a time.
func TestAccountApproval(t *testing.T) {
	f := setup(t)
	g := f.connect(connection.App{Name: "Codex"}, connection.Access{AllServers: true})
	chat := f.chat(g, "", "Tugas")
	ref, viewer := &core.Ref{ID: chat.ID, Name: chat.Label}, connection.Viewer{ID: f.user.ID}
	ask := connection.Ask{Kind: connection.KindAccount, Object: &core.Ref{ID: core.NewID(), Name: "Kantor"}, Server: &f.server, Folder: ptr("/srv/app"), Reason: "berat"}
	forTask := ask
	forTask.Task = &core.Ref{ID: core.NewID(), Name: "Uji"}
	use := func(ask connection.Ask) uuid.UUID {
		t.Helper()
		id, err := f.svc.Use(f.ctx, g, ref, ask)
		f.must(err)
		return id
	}
	for _, ask := range []connection.Ask{forTask, ask} { // that of a task counts for nothing else
		r, err := f.svc.RequestAccess(f.ctx, g, ref, ask)
		f.must(err)
		if r.Account == nil || r.Account.Name != "Kantor" || r.Server == nil || (r.Task != nil) != (ask.Task != nil) {
			t.Errorf("%+v", r)
		}
		if id := use(ask); id != uuid.Nil {
			t.Error("a question is no answer")
		}
		_, err = f.svc.Decide(f.ctx, viewer, r.ID, true, false)
		f.must(err)
	}
	elsewhere := ask
	elsewhere.Folder = ptr("/srv/lain")
	if id := use(elsewhere); id != uuid.Nil {
		t.Error("an approval counts in another folder")
	}
	id := use(ask)
	if id == uuid.Nil || use(ask) != uuid.Nil {
		t.Error("an approval is good for one use")
	}
	f.must(f.svc.Unused(f.ctx, id))
	if use(ask) != id {
		t.Error("an approval that was given back is gone")
	}
	r, err := f.svc.RequestAccess(f.ctx, g, ref, elsewhere)
	f.must(err)
	f.must(f.svc.Withdraw(f.ctx, r.ID))
	if _, err := f.svc.Decide(f.ctx, viewer, r.ID, true, false); core.ErrorCode(err) != "already_decided" {
		t.Errorf("a withdrawn request: %v", err)
	}
}

func TestOwner(t *testing.T) {
	f := setup(t)
	var ended []uuid.UUID
	f.svc.OnRevoked(func(_ context.Context, id uuid.UUID) { ended = append(ended, id) })
	g := f.connect(connection.App{Name: "Codex"}, connection.Access{AllServers: true})
	if _, err := f.svc.Approve(f.ctx, "c", connection.App{Name: "Codex"}, nil, "", connection.Access{ServerIDs: []uuid.UUID{core.NewID()}}); core.ErrorCode(err) != "unknown_choice" {
		t.Errorf("an unknown server: %v", err)
	}
	if _, err := f.svc.Approve(f.ctx, "c", connection.App{Name: "Claude"}, &g.Connection.ID, "", connection.Access{}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("another app takes the connection over: %v", err)
	}

	// The connection follows its owner.
	f.owners[f.user.ID] = permission.Set{permission.ServerRead}
	if f.grant(g.Connection.ID).Active() == nil {
		t.Error("the owner may not use connections any more")
	}
	c, err := f.svc.Get(f.ctx, connection.Viewer{ID: f.user.ID}, g.Connection.ID)
	f.must(err)
	if c.Status != "blocked" {
		t.Errorf("status %s", c.Status)
	}

	f.must(f.svc.Disconnect(f.ctx, g.Connection.ID))
	if len(ended) != 1 || ended[0] != g.Connection.ID {
		t.Errorf("ended %v", ended)
	}
	if _, err := f.svc.Grant(f.ctx, g.Connection.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("a revoked connection: %v", err)
	}
	if has, err := f.svc.HasOwner(f.ctx, f.user.ID); err != nil || has {
		t.Errorf("owner of nothing: %v %v", has, err)
	}
}
