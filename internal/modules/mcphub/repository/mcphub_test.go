package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/mcphub"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common/pgtest"
	airepo "github.com/alphanusa/public_jentera_be/internal/modules/ai/repository"
	auditrepo "github.com/alphanusa/public_jentera_be/internal/modules/audit/repository"
	connectionrepo "github.com/alphanusa/public_jentera_be/internal/modules/connection/repository"
	emergencyrepo "github.com/alphanusa/public_jentera_be/internal/modules/emergency/repository"
)

type owners struct{}

func (owners) Permissions(context.Context, uuid.UUID) (permission.Set, error) {
	return permission.All, nil
}

// upstream is an MCP server as somebody else runs it.
type upstream struct {
	*httptest.Server
	mu      sync.Mutex
	want    string // the Authorization header that it takes, or "" for any
	calls   []string
	broken  bool // file_versions fails
	forget  bool // it loses its sessions once
	queries []string
}

func (u *upstream) seen() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.calls)
}

func (u *upstream) set(f func()) {
	u.mu.Lock()
	defer u.mu.Unlock()
	f()
}

func newUpstream(t *testing.T, sse bool) *upstream {
	u := &upstream{}
	server := sdk.NewServer(&sdk.Implementation{Name: "desain", Version: "1"}, &sdk.ServerOptions{Instructions: "Buka file dulu."})
	schema := json.RawMessage(`{"type":"object","properties":{"fileId":{"type":"string"},"text":{"type":"string"},"n":{"type":"integer"}},"additionalProperties":false}`)
	add := func(tool *sdk.Tool) {
		tool.InputSchema = schema
		if tool.Name == "file_versions" {
			tool.InputSchema = json.RawMessage(`{"type":"object"}`)
		}
		server.AddTool(tool, func(_ context.Context, r *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			u.set(func() { u.calls = append(u.calls, r.Params.Name+" "+string(r.Params.Arguments)) })
			result := &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "jawaban " + r.Params.Name}}}
			if strings.Contains(string(r.Params.Arguments), "gagal") || r.Params.Name == "file_versions" && u.broken {
				result.SetError(fmt.Errorf("tidak bisa"))
			}
			return result, nil
		})
	}
	destroys := true
	add(&sdk.Tool{Name: "read_shape", Description: "Membaca bentuk", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}})
	add(&sdk.Tool{Name: "edit_shape", Description: "Mengubah bentuk"})
	add(&sdk.Tool{Name: "delete_shape", Description: "Menghapus", Annotations: &sdk.ToolAnnotations{DestructiveHint: &destroys}})
	add(&sdk.Tool{Name: "file_versions", Description: "Versi file"})
	var handler http.Handler = sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	if sse {
		handler = sdk.NewSSEHandler(func(*http.Request) *sdk.Server { return server }, nil)
	}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		want, forget := u.want, u.forget && r.Header.Get("Mcp-Session-Id") != ""
		if forget {
			u.forget = false
		}
		u.queries = append(u.queries, r.URL.RawQuery)
		u.mu.Unlock()
		switch {
		case want != "" && r.Header.Get("Authorization") != want:
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+u.URL+`/.well-known/oauth-protected-resource/mcp"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case forget:
			http.Error(w, "session not found", http.StatusNotFound)
		default:
			handler.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(u.CloseClientConnections)
	return u
}

type fixture struct {
	*testing.T
	db          *gorm.DB
	hub         *mcphub.Service
	connections *connection.Service
	audit       *audit.Service
	user        core.Ref
	viewer      connection.Viewer
	ctx         context.Context // of the user
	jentera     *httptest.Server
	mu          sync.Mutex
	told        []string // notifications
}

func setup(t *testing.T) *fixture {
	db := pgtest.Pool(t)
	f := &fixture{T: t, db: db, user: core.Ref{ID: core.NewID(), Name: "Dana"}}
	t.Cleanup(func() {
		for _, of := range []string{"mcphub.servers WHERE owner_id", "ai.runs WHERE started_by_id", "connection.connections WHERE owner_id", "audit.logs WHERE actor_id", "audit.activities WHERE actor_id"} {
			if err := db.Exec("DELETE FROM "+of+" = ?", f.user.ID).Error; err != nil {
				t.Error(err)
			}
		}
	})
	f.viewer, f.ctx = connection.Viewer{ID: f.user.ID}, core.WithActor(context.Background(), f.user)
	events := core.NewEvents()
	f.audit = audit.New(auditrepo.New(db))
	f.connections = connection.New(connectionrepo.New(db), owners{}, func(context.Context, uuid.UUID) (string, error) { return "", core.ErrNotFound }, f.audit, events)
	vault, err := core.NewVault(strings.Repeat("ab", 32))
	f.must(err)
	deps := mcphub.Deps{Repo: New(db), Vault: vault, Connections: f.connections, AI: ai.New(airepo.New(db), nil, nil, f.audit, events),
		Emergency: emergency.New(emergencyrepo.New(db), f.audit, events), Audit: f.audit, Events: events, Version: "1", Local: true,
		Notify: func(_ context.Context, _, _ uuid.UUID, title, _, _ string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.told = append(f.told, title)
		}}
	var handler http.Handler
	f.jentera = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(f.jentera.CloseClientConnections)
	deps.URL = f.jentera.URL
	f.hub = mcphub.New(deps)
	handler = f.hub.AgentHandler()
	f.connections.MCPs(f.hub.Name)
	return f
}

func (f *fixture) must(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

func ptr[T any](v T) *T { return &v }

func (f *fixture) add(in mcphub.Input) *mcphub.Server {
	f.Helper()
	if in.Name == nil {
		in.Name = ptr("Desain")
	}
	m, err := f.hub.Create(f.ctx, in)
	f.must(err)
	return m
}

// chat returns an app with a chat that said what it will do, and the context of its work.
func (f *fixture) chat(ids ...uuid.UUID) (*connection.Grant, context.Context) {
	f.Helper()
	row, err := f.connections.Approve(f.ctx, "client", connection.App{Name: "Claude"}, nil, "", connection.Access{MCPIDs: ids})
	f.must(err)
	g, err := f.connections.Grant(f.ctx, row.ID)
	f.must(err)
	chat, err := f.connections.Register(f.ctx, g, connection.Registration{Label: "Desain login"})
	f.must(err)
	ctx, err := f.audit.Begin(core.WithVia(f.ctx, core.Via{Connection: g.Ref(), Chat: &core.Ref{ID: chat.ID, Name: chat.Label}}), "Desain halaman login")
	f.must(err)
	return g, ctx
}

// agent starts a run with MCP servers and connects to the first as Codex would.
func (f *fixture) agent(ctx context.Context, servers ...*mcphub.Server) (*ai.RunRecord, *sdk.ClientSession) {
	f.Helper()
	ctx, err := f.audit.BeginAgent(ctx, "Bikin navbar dan isi", ai.Codex, nil)
	f.must(err)
	via, token := core.ViaFrom(ctx), core.RandomToken()
	run := &ai.RunRecord{ID: core.NewID(), SessionID: ptr(core.NewID()), SessionName: "Navbar", ServerID: core.NewID(), ServerName: "dev", Provider: ai.Codex, AccountID: core.NewID(), AccountLabel: "a",
		State: ai.Working, StateAt: time.Now(), ConnectionID: &via.Connection.ID, ChatID: &via.Chat.ID, ChatName: &via.Chat.Name, StartedByID: f.user.ID, StartedByName: f.user.Name,
		ActivityID: via.Activity, MCPTokenHash: core.HashToken(token), Results: []ai.Result{}, StartedAt: time.Now()}
	for _, m := range servers {
		run.MCPs = append(run.MCPs, core.Ref{ID: m.ID, Name: m.Name})
	}
	f.must(f.db.Table("ai.runs").Create(run).Error)
	return run, f.dial(token, servers[0].ID)
}

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

func (f *fixture) dial(token string, id uuid.UUID) *sdk.ClientSession {
	f.Helper()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "codex"}, nil).Connect(context.Background(),
		&sdk.StreamableClientTransport{Endpoint: f.jentera.URL + mcphub.AgentPath + id.String(), HTTPClient: &http.Client{Transport: bearer(token)}, DisableStandaloneSSE: true}, nil)
	f.must(err)
	f.Cleanup(func() { _ = session.Close() })
	return session
}

func (f *fixture) call(session *sdk.ClientSession, tool string, arguments map[string]any) *sdk.CallToolResult {
	f.Helper()
	result, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: tool, Arguments: arguments})
	f.must(err)
	return result
}

func text(r *sdk.CallToolResult) string { return r.Content[0].(*sdk.TextContent).Text }

// answer waits for the next question to the user and answers it.
func (f *fixture) answer(approve, forChat bool) *connection.AccessRequest {
	f.Helper()
	for range 100 {
		list, err := f.connections.AccessRequests(f.ctx, f.viewer)
		f.must(err)
		if len(list) > 0 {
			_, err := f.connections.Decide(f.ctx, f.viewer, list[0].ID, approve, forChat)
			f.must(err)
			return list[0]
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.Fatal("nobody asked")
	return nil
}

func (f *fixture) logs(action string) []audit.Log {
	f.Helper()
	var rows []audit.Log
	f.must(f.db.Table("audit.logs").Where("action = ? AND actor_id = ?", action, f.user.ID).Order("id").Find(&rows).Error)
	return rows
}

func TestServers(t *testing.T) {
	t.Parallel()
	f, u := setup(t), newUpstream(t, false)
	u.want = "Bearer kunci-rahasia"

	m := f.add(mcphub.Input{URL: ptr(u.URL + "/mcp?userToken=di-alamat"), Key: ptr("kunci-rahasia")})
	if m.Status != mcphub.StatusReady || len(m.Tools) != 4 || m.URL != u.URL+"/mcp" || !m.KeyInURL || *m.Header != "Authorization" || m.RestorePoints == nil {
		t.Fatalf("%+v", m)
	}
	if !slices.Contains(u.queries, "userToken=di-alamat") {
		t.Errorf("the key in the address did not arrive: %v", u.queries)
	}
	if raw, _ := json.Marshal(m); strings.Contains(string(raw), "rahasia") || strings.Contains(string(raw), "di-alamat") {
		t.Errorf("the API shows a key: %s", raw)
	}
	stored, err := New(f.db).Find(f.ctx, m.ID)
	f.must(err)
	if len(stored.Secret) == 0 || strings.Contains(string(stored.Secret), "rahasia") {
		t.Error("the key is stored as it is")
	}
	if second := f.add(mcphub.Input{URL: ptr(u.URL)}); second.Status != mcphub.StatusLoginNeeded || second.Auth != mcphub.AuthLogin {
		t.Errorf("without a key: %+v", second)
	}
	if wrong := f.add(mcphub.Input{URL: ptr(u.URL), Key: ptr("salah")}); wrong.Status != mcphub.StatusFailed || !strings.Contains(*wrong.Problem, "ditolak") {
		t.Errorf("with a wrong key: %+v", wrong)
	}

	// Another address must not get the key.
	other := newUpstream(t, false)
	moved, err := f.hub.Update(f.ctx, f.viewer, m.ID, mcphub.Input{URL: ptr(other.URL)})
	if f.must(err); moved.Header != nil || moved.KeyInURL || moved.Status != mcphub.StatusReady {
		t.Errorf("the key moved along: %+v", moved)
	}
	for _, address := range []string{"ftp://x", "http://contoh.id/mcp", "https://a:b@contoh.id/", f.jentera.URL + "/mcp", "bukan alamat"} {
		if _, err := f.hub.Create(f.ctx, mcphub.Input{Name: ptr("X"), URL: &address}); err == nil {
			t.Errorf("%s was taken", address)
		}
	}

	eve := connection.Viewer{ID: core.NewID()}
	if _, err := f.hub.Get(f.ctx, eve, m.ID); err != core.ErrNotFound {
		t.Errorf("another user sees it: %v", err)
	}
	if _, err := f.hub.Update(f.ctx, connection.Viewer{ID: eve.ID, Admin: true}, m.ID, mcphub.Input{Note: ptr("x")}); core.ErrorCode(err) != "not_owner" {
		t.Errorf("an admin changes it: %v", err)
	}
	f.must(f.hub.Delete(f.ctx, connection.Viewer{ID: eve.ID, Admin: true}, m.ID))
}

func TestOldTransport(t *testing.T) {
	t.Parallel()
	f, u := setup(t), newUpstream(t, true)
	m := f.add(mcphub.Input{URL: &u.URL})
	if m.Status != mcphub.StatusReady || len(m.Tools) != 4 {
		t.Fatalf("%+v %v", m, m.Problem)
	}
	g, ctx := f.chat(m.ID)
	result, err := f.hub.Use(ctx, g, mcphub.Use{MCP: m.ID, Tool: "read_shape", Arguments: json.RawMessage(`{"text":"x"}`)})
	if f.must(err); text(result) != "jawaban read_shape" {
		t.Error(text(result))
	}
}

func TestAgent(t *testing.T) {
	t.Parallel()
	f, u := setup(t), newUpstream(t, false)
	m := f.add(mcphub.Input{URL: &u.URL})
	other := f.add(mcphub.Input{URL: &u.URL})
	_, err := f.hub.Update(f.ctx, f.viewer, m.ID, mcphub.Input{Rules: map[string]string{"delete_shape": mcphub.Off}})
	f.must(err)
	_, ctx := f.chat(m.ID)
	run, session := f.agent(ctx, m, other)

	tools, err := session.ListTools(context.Background(), nil)
	f.must(err)
	if len(tools.Tools) != 3 || tools.CacheScope != "private" {
		t.Errorf("%d tools, %q", len(tools.Tools), tools.CacheScope)
	}
	if raw, _ := json.Marshal(tools.Tools[0].InputSchema); !strings.Contains(string(raw), `"required":["jentera_step"]`) || !strings.Contains(string(raw), `"fileId"`) {
		t.Errorf("%s", raw)
	}
	if r := f.call(session, "read_shape", map[string]any{"text": "x"}); !r.IsError || !strings.Contains(text(r), "jentera_step") {
		t.Errorf("without a step: %s", text(r))
	}
	if r := f.call(session, "delete_shape", map[string]any{"jentera_step": "Bikin navbar"}); !r.IsError || !strings.Contains(text(r), "unknown_tool") {
		t.Errorf("a tool that is off: %s", text(r))
	}
	if r := f.call(session, "read_shape", map[string]any{"jentera_step": "Bikin navbar", "text": "token=abcdef123456", "n": 9007199254740993}); r.IsError || text(r) != "jawaban read_shape" {
		t.Errorf("%s", text(r))
	}
	if seen := u.seen(); len(seen) != 1 || strings.Contains(seen[0], "jentera_step") || !strings.Contains(seen[0], "token=abcdef123456") {
		t.Errorf("the server got %v", seen)
	}

	// A change waits for the user, and an approval is for one call.
	done := make(chan *sdk.CallToolResult, 1)
	go func() {
		done <- f.call(session, "edit_shape", map[string]any{"jentera_step": "Isi", "fileId": "berkas", "text": "halo"})
	}()
	asked := f.answer(true, false)
	if asked.Kind != connection.KindMCPCall || *asked.Tool != "edit_shape" || asked.MCP.ID != m.ID || *asked.Arguments != `{"fileId":"berkas","text":"halo"}` || asked.Session.ID != *run.SessionID ||
		*asked.Purpose != "Bikin navbar dan isi" || *asked.Step != "Isi" {
		t.Errorf("%+v", asked)
	}
	if r := <-done; r.IsError {
		t.Error(text(r))
	}
	if seen := u.seen(); len(seen) != 3 || !strings.HasPrefix(seen[1], "file_versions") || !strings.Contains(seen[1], "Jentera: Bikin navbar dan isi") || !strings.HasPrefix(seen[2], "edit_shape") {
		t.Errorf("no version before the first change: %v", seen)
	}
	go func() {
		done <- f.call(session, "edit_shape", map[string]any{"jentera_step": "Isi", "fileId": "berkas", "text": "lagi"})
	}()
	f.answer(false, false)
	if r := <-done; !r.IsError || !strings.Contains(text(r), "denied") {
		t.Errorf("refused: %s", text(r))
	}
	go func() {
		done <- f.call(session, "edit_shape", map[string]any{"jentera_step": "Isi", "fileId": "berkas", "text": "terus"})
	}()
	f.answer(true, true)
	<-done
	if r := f.call(session, "edit_shape", map[string]any{"jentera_step": "Isi", "fileId": "berkas", "text": "tanpa tanya"}); r.IsError {
		t.Error(text(r))
	}
	if seen := u.seen(); len(seen) != 5 {
		t.Errorf("%v", seen)
	}

	// The log has all of it, without what looks like a secret.
	calls := f.logs("mcp.call")
	if len(calls) != 4 || *calls[0].ActivityID != *run.ActivityID || calls[0].StepID == nil || *calls[0].SessionID != *run.SessionID || !strings.Contains(string(calls[0].Details), "[disaring]") ||
		strings.Contains(string(calls[0].Details), "abcdef") || *calls[0].StepID == *calls[1].StepID {
		t.Errorf("%+v", calls)
	}
	if len(f.logs("mcp.restore_point")) != 1 {
		t.Error("the version is not in the log")
	}

	// The last answer was for the whole chat, so its next agent is not asked about.
	edit := func(session *sdk.ClientSession) {
		done <- f.call(session, "edit_shape", map[string]any{"jentera_step": "Isi", "fileId": "berkas", "text": "sama"})
	}
	_, next := f.agent(ctx, m)
	go edit(next)
	if r := <-done; r.IsError {
		t.Error(text(r))
	}
	// New rules end that. One answer is then for all agents of the chat that wait.
	_, err = f.hub.Update(f.ctx, f.viewer, m.ID, mcphub.Input{Rules: map[string]string{"edit_shape": mcphub.Ask}})
	f.must(err)
	go edit(session)
	go edit(next)
	for waiting := 0; waiting < 2; time.Sleep(20 * time.Millisecond) {
		list, err := f.connections.AccessRequests(f.ctx, f.viewer)
		f.must(err)
		waiting = len(list)
	}
	f.answer(true, true)
	for range 2 {
		if r := <-done; r.IsError {
			t.Error(text(r))
		}
	}
	// Another chat is asked about.
	_, elsewhere := f.chat(m.ID)
	_, stranger := f.agent(elsewhere, m)
	go edit(stranger)
	f.answer(false, false)
	if r := <-done; !r.IsError || !strings.Contains(text(r), "denied") {
		t.Errorf("another chat: %s", text(r))
	}

	// It may not use what the connection may not, and nothing after it ended.
	if _, err := sdk.NewClient(&sdk.Implementation{Name: "codex"}, nil).Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: f.jentera.URL + mcphub.AgentPath + other.ID.String()}, nil); err == nil {
		t.Error("connected without a token")
	}
	f.must(f.db.Table("ai.runs").Where("id = ?", run.ID).Update("ended_at", time.Now()).Error)
	if _, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "read_shape", Arguments: map[string]any{"jentera_step": "Isi"}}); err == nil {
		t.Error("the token works after the session")
	}
}

func TestAgentGone(t *testing.T) {
	t.Parallel()
	f, u := setup(t), newUpstream(t, false)
	m := f.add(mcphub.Input{URL: &u.URL})
	_, ctx := f.chat(m.ID)
	run, session := f.agent(ctx, m)
	done := make(chan *sdk.CallToolResult, 1)
	go func() { done <- f.call(session, "delete_shape", map[string]any{"jentera_step": "Isi"}) }()
	for len(f.pending()) == 0 {
		time.Sleep(50 * time.Millisecond)
	}
	f.hub.Ended(f.ctx, run)
	if r := <-done; !r.IsError || len(f.pending()) != 0 || len(u.seen()) != 0 {
		t.Errorf("%s, %d questions, %v", text(r), len(f.pending()), u.seen())
	}
}

func (f *fixture) pending() []*connection.AccessRequest {
	f.Helper()
	list, err := f.connections.AccessRequests(f.ctx, f.viewer)
	f.must(err)
	return list
}

func TestApp(t *testing.T) {
	t.Parallel()
	f, u := setup(t), newUpstream(t, false)
	m := f.add(mcphub.Input{URL: &u.URL})
	g, ctx := f.chat()
	use := func(in mcphub.Use) (string, error) {
		result, err := f.hub.Use(ctx, g, in)
		if err != nil {
			return "", err
		}
		return text(result), nil
	}
	read := mcphub.Use{MCP: m.ID, Tool: "read_shape"}
	if _, err := use(read); core.ErrorCode(err) != "mcp_not_allowed" {
		t.Errorf("without access: %v", err)
	}
	ref := core.Ref{ID: m.ID, Name: m.Name}
	r, err := f.connections.RequestAccess(ctx, g, core.ViaFrom(ctx).Chat, connection.Ask{Kind: connection.KindMCP, Object: &ref, Reason: "untuk desain"})
	f.must(err)
	_, err = f.connections.Decide(f.ctx, f.viewer, r.ID, true, false)
	f.must(err)
	g, err = f.connections.Grant(f.ctx, g.Connection.ID)
	f.must(err)
	if got, err := use(read); err != nil || got != "jawaban read_shape" {
		t.Errorf("%s %v", got, err)
	}
	u.set(func() { u.forget = true })
	if got, err := use(read); err != nil || got != "jawaban read_shape" { // the server lost the session in between
		t.Errorf("%s %v", got, err)
	}

	// What needs a yes is done as the user saw it, once, and with a version first.
	u.set(func() { u.broken = true })
	_, err = use(mcphub.Use{MCP: m.ID, Tool: "edit_shape", Arguments: json.RawMessage(`{"fileId":"a","text":"satu"}`)})
	var needed *core.APIError
	if core.ErrorCode(err) != "approval_needed" {
		t.Fatal(err)
	}
	needed = err.(*core.APIError)
	request := mcphub.Use{Request: needed.Data.(map[string]any)["request_id"].(uuid.UUID)}
	if _, err := use(request); core.ErrorCode(err) != "approval_needed" {
		t.Errorf("before the answer: %v", err)
	}
	f.answer(true, false)
	if _, err := use(request); core.ErrorCode(err) != "restore_point_failed" {
		t.Errorf("without a version: %v", err)
	}
	u.set(func() { u.broken = false })
	if got, err := use(request); err != nil || got != "jawaban edit_shape" {
		t.Errorf("%s %v", got, err)
	}
	if _, err := use(request); core.ErrorCode(err) != "already_used" {
		t.Errorf("a second time: %v", err)
	}
	if last := u.seen(); last[len(last)-1] != `edit_shape {"fileId":"a","text":"satu"}` {
		t.Errorf("%v", last)
	}

	// Going around in circles.
	for i := range 12 {
		if _, err := use(mcphub.Use{MCP: m.ID, Tool: "read_shape", Arguments: json.RawMessage(fmt.Sprintf(`{"n":%d}`, i%2))}); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if _, err := use(read); core.ErrorCode(err) != "paused" {
		t.Errorf("not paused: %v", err)
	}
	if asked := f.answer(true, false); asked.Kind != connection.KindMCPPause || !strings.Contains(asked.Reason, "bergantian") {
		t.Errorf("%+v", asked)
	}
	for range 12 {
		if _, err := use(read); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := use(read); core.ErrorCode(err) != "paused" {
		t.Errorf("not paused again: %v", err)
	}
	f.answer(false, false)
	if _, err := use(mcphub.Use{MCP: m.ID, Tool: "read_shape", Arguments: json.RawMessage(`{"n":5}`)}); core.ErrorCode(err) != "stopped" {
		t.Errorf("goes on after a no: %v", err)
	}
	if ctx, err = f.audit.Begin(ctx, "Sesuatu yang lain"); err != nil {
		t.Fatal(err)
	}
	limit := 2
	_, err = f.hub.Update(f.ctx, f.viewer, m.ID, mcphub.Input{CallLimit: ptr(&limit)})
	f.must(err)
	for range 2 {
		if _, err := use(read); err != nil {
			t.Errorf("another purpose: %v", err)
		}
	}
	if _, err := use(read); core.ErrorCode(err) != "paused" {
		t.Errorf("more calls than the user set: %v", err)
	}
}

func TestLogin(t *testing.T) {
	t.Parallel()
	f, u := setup(t), newUpstream(t, false)
	u.want = "Bearer pertama"
	provider := http.NewServeMux()
	auth := httptest.NewServer(provider)
	defer auth.Close()
	tokens := make(chan url.Values, 10)
	reply := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	provider.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, map[string]any{"issuer": auth.URL, "authorization_endpoint": auth.URL + "/authorize", "token_endpoint": auth.URL + "/token", "registration_endpoint": auth.URL + "/register",
			"response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"S256"}, "grant_types_supported": []string{"authorization_code", "refresh_token"}})
	})
	provider.HandleFunc("/register", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 201, map[string]any{"client_id": "jentera-di-sana", "redirect_uris": []string{f.jentera.URL + "/koneksi/mcp/masuk"}})
	})
	provider.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		tokens <- r.Form
		switch r.Form.Get("refresh_token") {
		case "":
			reply(w, 200, map[string]any{"access_token": "pertama", "token_type": "Bearer", "expires_in": 11, "refresh_token": "segar"})
		case "segar":
			u.set(func() { u.want = "Bearer kedua" })
			reply(w, 200, map[string]any{"access_token": "kedua", "token_type": "Bearer", "expires_in": 12, "refresh_token": "habis"})
		default:
			reply(w, 400, map[string]any{"error": "invalid_grant"})
		}
	})
	real := u.Config.Handler
	u.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/.well-known/oauth-protected-resource") {
			reply(w, 200, map[string]any{"resource": u.URL + "/mcp", "authorization_servers": []string{auth.URL}})
			return
		}
		real.ServeHTTP(w, r)
	})

	m := f.add(mcphub.Input{URL: ptr(u.URL + "/mcp")})
	if m.Status != mcphub.StatusLoginNeeded {
		t.Fatalf("%+v", m)
	}
	address, err := f.hub.StartLogin(f.ctx, f.viewer, m.ID)
	f.must(err)
	to, err := url.Parse(address)
	f.must(err)
	q := to.Query()
	if q.Get("client_id") != "jentera-di-sana" || q.Get("code_challenge") == "" || q.Get("redirect_uri") != f.jentera.URL+"/koneksi/mcp/masuk" {
		t.Errorf("%s", address)
	}
	if _, err := f.hub.FinishLogin(core.WithActor(f.ctx, core.Ref{ID: core.NewID()}), q.Get("state"), "kode", ""); core.ErrorCode(err) != "login_expired" {
		t.Errorf("another user ends the login: %v", err)
	}
	m, err = f.hub.FinishLogin(f.ctx, q.Get("state"), "kode", "")
	f.must(err)
	if m.Status != mcphub.StatusReady || len(m.Tools) != 4 || (<-tokens).Get("code") != "kode" {
		t.Errorf("%+v", m)
	}
	if _, err := f.hub.FinishLogin(f.ctx, q.Get("state"), "kode", ""); core.ErrorCode(err) != "login_expired" {
		t.Errorf("a login works twice: %v", err)
	}

	// The token is over soon. It is renewed, until the server does not want to.
	g, ctx := f.chat(m.ID)
	time.Sleep(time.Second) // a token counts as over ten seconds before it is
	if _, err := f.hub.Use(ctx, g, mcphub.Use{MCP: m.ID, Tool: "read_shape"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if _, err := f.hub.Use(ctx, g, mcphub.Use{MCP: m.ID, Tool: "read_shape"}); core.ErrorCode(err) != "mcp_login_needed" {
		t.Errorf("after the last token: %v", err)
	}
	if m, err = f.hub.Get(f.ctx, f.viewer, m.ID); err != nil || m.Status != mcphub.StatusLoginNeeded || !slices.Equal(f.told, []string{"MCP perlu login"}) {
		t.Errorf("%+v %v %v", m, err, f.told)
	}
}
