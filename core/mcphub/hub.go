package mcphub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/permission"
)

// Deps are the parts of Jentera that the hub uses.
type Deps struct {
	Repo        Repository
	Vault       *core.Vault
	Connections *connection.Service
	AI          *ai.Service
	Emergency   *emergency.Service
	Audit       *audit.Service
	Events      *core.Events
	// Notify tells a person about their server, on a page of the web app.
	Notify  func(ctx context.Context, userID, id uuid.UUID, title, body, page string)
	Version string
	URL     string // of the web app; empty when servers cannot reach this Jentera
	Local   bool   // MCP servers on this machine are allowed
}

// Service keeps the MCP servers and passes the calls on.
type Service struct {
	Deps
	transport http.RoundTripper

	mu      sync.Mutex
	links   map[linkKey]*link
	callers map[uuid.UUID]*state
	logins  map[string]*pending // by their state parameter

	tokens sync.Mutex // held while a token is renewed
}

// New makes the service.
func New(deps Deps) *Service {
	return &Service{Deps: deps, transport: transport(deps.Local), links: map[linkKey]*link{}, callers: map[uuid.UUID]*state{}, logins: map[string]*pending{}}
}

// Start closes what nobody uses any more, until ctx ends.
func (s *Service) Start(ctx context.Context) {
	core.Background.Go("Closing unused links to MCP servers failed", func() {
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				s.drop(func(linkKey, *link) bool { return true })
				return
			case now := <-tick.C:
				s.drop(func(_ linkKey, l *link) bool { return now.Sub(l.used) > idleFor })
				s.mu.Lock()
				for key, st := range s.callers {
					if now.Sub(st.used) > keepState {
						delete(s.callers, key)
					}
				}
				s.mu.Unlock()
			}
		}
	})
}

// find returns a server that the viewer may see. Only its owner may use it.
func (s *Service) find(ctx context.Context, viewer connection.Viewer, id uuid.UUID) (*Record, error) {
	m, err := s.Repo.Find(ctx, id)
	if err == nil && !viewer.Admin && m.OwnerID != viewer.ID {
		err = core.ErrNotFound
	}
	return m, err
}

// List returns the servers that the viewer may see.
func (s *Service) List(ctx context.Context, viewer connection.Viewer) ([]*Server, error) {
	owner := &viewer.ID
	if viewer.Admin {
		owner = nil
	}
	rows, err := s.Repo.List(ctx, owner)
	list := make([]*Server, len(rows))
	for i := range rows {
		list[i] = s.view(&rows[i])
	}
	return list, err
}

func (s *Service) Get(ctx context.Context, viewer connection.Viewer, id uuid.UUID) (*Server, error) {
	m, err := s.find(ctx, viewer, id)
	if err != nil {
		return nil, err
	}
	return s.view(m), nil
}

// Name returns the name of a server of owner.
func (s *Service) Name(ctx context.Context, owner, id uuid.UUID) (string, error) {
	m, err := s.Repo.Find(ctx, id)
	if err != nil {
		return "", err
	}
	if m.OwnerID != owner {
		return "", core.ErrNotFound
	}
	return m.Name, nil
}

// Input is a new server, or what changes of one: nil leaves a field as it is.
type Input struct {
	Name *string
	URL  *string
	Note *string
	// Header and Key are for a server that takes a key in a header.
	Header, Key *string
	// ClientID and ClientSecret are for a login where Jentera cannot register itself.
	ClientID, ClientSecret *string

	Changing      *string
	Rules         map[string]string // by tool; "" goes back to the rule for all
	CallLimit     **int
	RestorePoints *bool
}

// Create adds a server for the user in ctx and looks at it.
func (s *Service) Create(ctx context.Context, in Input) (*Server, error) {
	user := core.Actor(ctx)
	m := &Record{ID: core.NewID(), OwnerID: user.ID, OwnerName: user.Name, Auth: AuthNone, Status: StatusFailed, Tools: []*sdk.Tool{}, Changing: Ask, Rules: map[string]string{},
		RestorePoints: true, CreatedAt: time.Now()}
	if _, err := s.set(m, in); err != nil {
		return nil, err
	}
	s.look(ctx, m, nil)
	if m.Problem != nil && *m.Problem == errOwn.Message {
		return nil, errOwn
	}
	if err := s.nameIt(ctx, m); err != nil {
		return nil, err
	}
	if err := s.Repo.Create(ctx, m); err != nil {
		return nil, err
	}
	s.record(ctx, "mcp.create", m, map[string]any{"url": m.URL, "auth": m.Auth})
	return s.view(m), nil
}

// nameIt gives a server a slug that no other of its owner has.
func (s *Service) nameIt(ctx context.Context, m *Record) error {
	rows, err := s.Repo.List(ctx, &m.OwnerID)
	name := slug(m.Name)
	m.Slug = name
	for n := 2; slices.ContainsFunc(rows, func(other Record) bool { return other.Slug == m.Slug && other.ID != m.ID }); n++ {
		m.Slug = fmt.Sprintf("%s_%d", name, n)
	}
	return err
}

// set changes a server by in, and returns the columns that changed.
func (s *Service) set(m *Record, in Input) (columns []string, err error) {
	keys, err := s.open(m)
	if err != nil {
		return nil, err
	}
	changed := func(names ...string) { columns = append(columns, names...) }
	if in.Name != nil {
		if m.Name = strings.TrimSpace(*in.Name); m.Name == "" {
			return nil, core.NewError(http.StatusBadRequest, "validation_error", "Nama harus diisi")
		}
		changed("name", "slug")
	}
	if in.Note != nil {
		m.Note = strings.TrimSpace(*in.Note)
		changed("note")
	}
	if in.URL != nil {
		plain, query, err := s.address(*in.URL)
		if err != nil {
			return nil, err
		}
		if origin(plain) != origin(m.URL) { // a key is for one server only
			*keys = secret{}
			m.Auth = AuthNone
		}
		m.URL, keys.Query = plain, query
		changed("url", "auth", "secret")
	}
	if in.Key != nil {
		keys.Header, keys.Key, keys.Login = "", strings.TrimSpace(*in.Key), nil
		m.Auth = AuthNone
		if keys.Key != "" {
			keys.Header = "Authorization"
			if in.Header != nil && strings.TrimSpace(*in.Header) != "" {
				keys.Header = http.CanonicalHeaderKey(strings.TrimSpace(*in.Header))
			}
			if keys.Header == "Authorization" && !strings.Contains(keys.Key, " ") {
				keys.Key = "Bearer " + keys.Key
			}
			if !headerOK(keys.Header, keys.Key) {
				return nil, core.NewError(http.StatusBadRequest, "bad_header", "Nama header atau kuncinya berisi karakter yang tidak boleh")
			}
			m.Auth = AuthHeader
		}
		changed("auth", "secret")
	}
	if in.ClientID != nil {
		keys.Login = nil
		if id := strings.TrimSpace(*in.ClientID); id != "" {
			keys.Login = &login{ClientID: id, Given: true}
			if in.ClientSecret != nil {
				keys.Login.ClientSecret = strings.TrimSpace(*in.ClientSecret)
			}
			keys.Header, keys.Key, m.Auth = "", "", AuthLogin
		}
		changed("auth", "secret")
	}
	if in.Changing != nil {
		m.Changing = *in.Changing
		changed("changing")
	}
	for tool, rule := range in.Rules {
		if rule == "" {
			delete(m.Rules, tool)
		} else {
			m.Rules[tool] = rule
		}
		changed("rules")
	}
	if in.CallLimit != nil {
		m.CallLimit = *in.CallLimit
		changed("call_limit")
	}
	if in.RestorePoints != nil {
		m.RestorePoints = *in.RestorePoints
		changed("restore_points")
	}
	return columns, s.seal(m, keys)
}

func origin(address string) string {
	parts := strings.SplitN(address, "/", 4)
	return strings.Join(parts[:min(len(parts), 3)], "/")
}

func headerOK(name, value string) bool {
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return !strings.ContainsFunc(value, func(r rune) bool { return r < ' ' || r == 127 })
}

// Update changes a server, and looks at it again when its address or key changed.
func (s *Service) Update(ctx context.Context, viewer connection.Viewer, id uuid.UUID, in Input) (*Server, error) {
	m, err := s.find(ctx, viewer, id)
	if err != nil {
		return nil, err
	}
	if m.OwnerID != viewer.ID {
		return nil, errOwner
	}
	columns, err := s.set(m, in)
	if err != nil {
		return nil, err
	}
	if len(columns) == 0 {
		return s.view(m), nil
	}
	if slices.Contains(columns, "secret") {
		s.drop(func(key linkKey, _ *link) bool { return key.mcp == id })
		s.look(ctx, m, nil)
		columns = append(columns, looked...)
	}
	if slices.Contains(columns, "slug") {
		if err := s.nameIt(ctx, m); err != nil {
			return nil, err
		}
	}
	if err := s.Repo.Update(ctx, m, columns...); err != nil {
		return nil, err
	}
	fields := slices.DeleteFunc(slices.Clone(columns), func(c string) bool { return c == "slug" || c == "secret" || slices.Contains(looked, c) })
	details := map[string]any{"fields": slices.Compact(slices.Sorted(slices.Values(fields)))}
	if in.Rules != nil {
		details["rules"] = in.Rules
	}
	s.record(ctx, "mcp.update", m, details)
	return s.view(m), nil
}

var errOwner = core.NewError(http.StatusForbidden, "not_owner", "Hanya pemilik MCP ini yang bisa mengubahnya")

// Always lets a tool be used without a question from now on, as the user in ctx says.
func (s *Service) Always(ctx context.Context, id uuid.UUID, tool string) error {
	m, err := s.Repo.Find(ctx, id)
	if err != nil {
		return err
	}
	m.Rules[tool] = Allow
	if err := s.Repo.Update(ctx, m, "rules"); err != nil {
		return err
	}
	s.record(ctx, "mcp.update", m, map[string]any{"fields": []string{"rules"}, "rules": map[string]string{tool: Allow}})
	return nil
}

func (s *Service) Delete(ctx context.Context, viewer connection.Viewer, id uuid.UUID) error {
	m, err := s.find(ctx, viewer, id)
	if err != nil {
		return err
	}
	if err := s.Repo.Delete(ctx, id); err != nil {
		return err
	}
	s.drop(func(key linkKey, _ *link) bool { return key.mcp == id })
	s.record(ctx, "mcp.delete", m, map[string]any{"url": m.URL})
	return nil
}

// record notes what a person did with a server, and tells everybody that it changed.
func (s *Service) record(ctx context.Context, action string, m *Record, details map[string]any) {
	s.Audit.Record(ctx, audit.Entry{Action: action, MCP: m.ref(), Details: details})
	s.changed(m)
}

func (s *Service) changed(m *Record) {
	s.Events.Publish(core.Event{Type: "mcp.updated", Permission: permission.MCPManage, Data: map[string]any{"id": m.ID}})
}

// looked are the columns that look changes.
var looked = []string{"auth", "status", "problem", "checked_at", "instructions", "tools"}

// Check looks at a server again.
func (s *Service) Check(ctx context.Context, viewer connection.Viewer, id uuid.UUID) (*Server, error) {
	m, err := s.find(ctx, viewer, id)
	if err != nil {
		return nil, err
	}
	s.look(ctx, m, nil)
	if err := s.Repo.Update(ctx, m, looked...); err != nil {
		return nil, err
	}
	s.changed(m)
	return s.view(m), nil
}

// look asks a server for its tools and sets what it says, or why it said nothing. The
// tools of before stay then.
func (s *Service) look(ctx context.Context, m *Record, handler auth.OAuthHandler) {
	now := time.Now()
	err := func() error {
		if handler == nil {
			// Shorter than a request, whose result has to be stored too.
			wait := dialFor
			if end, ok := ctx.Deadline(); ok {
				wait = min(wait, time.Until(end)*3/4)
			}
			var cancel func()
			ctx, cancel = context.WithTimeout(ctx, wait)
			defer cancel()
		}
		session, _, err := s.dial(ctx, m, handler)
		if err != nil {
			return err
		}
		defer func() { _ = session.Close() }()
		tools := []*sdk.Tool{}
		for t, err := range session.Tools(ctx, nil) {
			if err != nil {
				return err
			}
			if tools = append(tools, t); len(tools) == maxTools {
				break
			}
		}
		m.Tools, m.Instructions = tools, session.InitializeResult().Instructions
		return nil
	}()
	m.CheckedAt, m.Status, m.Problem = &now, StatusReady, nil
	switch {
	case err == nil:
	case errors.Is(err, errLogin) && m.Auth != AuthHeader:
		m.Status, m.Auth = StatusLoginNeeded, AuthLogin
	default:
		text := problem(err)
		m.Status, m.Problem = StatusFailed, &text
	}
}

// problem tells a person why a server cannot be used.
func problem(err error) string {
	var known *core.APIError
	var dns *net.DNSError
	switch {
	case errors.Is(err, errLogin):
		return "Kuncinya ditolak. Isi kunci yang baru"
	case errors.As(err, &known):
		return known.Message
	case errors.As(err, &dns):
		return "Alamatnya tidak ditemukan"
	case errors.Is(err, context.DeadlineExceeded):
		return "Tidak menjawab dalam waktu yang wajar"
	}
	return "Tidak bisa tersambung: " + cut(err.Error(), 300)
}

func cut(text string, max int) string {
	text = strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), "\uFFFD")
	if runes := []rune(text); len(runes) > max {
		return string(runes[:max-1]) + "…"
	}
	return text
}

// troubled notes that a server did not take its key, tells the owner, and returns what the
// AI reads instead of err.
func (s *Service) troubled(ctx context.Context, m *Record, err error) error {
	if !errors.Is(err, errLogin) {
		if known := (*core.APIError)(nil); errors.As(err, &known) || ctx.Err() != nil {
			return err
		}
		slog.Warn("An MCP server cannot be reached", "mcp_id", m.ID, "error", err)
		return core.NewError(http.StatusBadGateway, "mcp_unreachable", problem(err))
	}
	ctx = context.WithoutCancel(ctx)
	now, err := s.Repo.Find(ctx, m.ID)
	if err != nil {
		return err
	}
	status := StatusLoginNeeded
	if now.Auth == AuthHeader {
		status = StatusFailed
		text := problem(errLogin)
		now.Problem = &text
	}
	if now.Status == status {
		return errLogin
	}
	now.Status = status
	if err := s.Repo.Update(ctx, now, "status", "problem"); err != nil {
		return err
	}
	s.changed(now)
	s.Notify(ctx, now.OwnerID, now.ID, "MCP perlu login", now.Name, "/koneksi/mcp/"+now.ID.String())
	return errLogin
}

// fresh returns a server with a list of its tools that is not old, if it answers.
func (s *Service) fresh(ctx context.Context, m *Record) *Record {
	if m.CheckedAt != nil && time.Since(*m.CheckedAt) < idleFor || m.Status == StatusLoginNeeded {
		return m
	}
	now := *m
	s.look(ctx, &now, nil)
	if now.Status != StatusReady { // the calls tell what is wrong
		return m
	}
	if err := s.Repo.Update(ctx, &now, looked...); err != nil {
		slog.Error("Storing the tools of an MCP server failed", "mcp_id", m.ID, "error", err)
	}
	return &now
}

// usable returns a server that the AI behind a grant may use now.
func (s *Service) usable(ctx context.Context, g *connection.Grant, id uuid.UUID) (*Record, error) {
	if err := g.Active(); err != nil {
		return nil, err
	}
	m, err := s.Repo.Find(ctx, id)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return nil, err
	}
	if err != nil || m.OwnerID != g.Connection.OwnerID || !g.MCP(id) {
		return nil, ErrNotAllowed
	}
	return m, nil
}

// ErrNotAllowed is the same for one that does not exist, so that ids cannot be tried.
var ErrNotAllowed = core.NewError(http.StatusForbidden, "mcp_not_allowed", "Koneksi ini tidak boleh memakai MCP itu. list_mcps menunjukkan yang boleh; minta yang lain dengan request_access")

// Usable returns the servers that the AI behind a grant may use.
func (s *Service) Usable(ctx context.Context, g *connection.Grant) ([]Record, error) {
	rows, err := s.Repo.List(ctx, &g.Connection.OwnerID)
	return slices.DeleteFunc(rows, func(m Record) bool { return !g.MCP(m.ID) }), err
}

// Offer is a tool as an app sees it before it calls it.
type Offer struct {
	Name, Description, Rule string
	Input                   any // its schema
}

// Tools returns what a server says about itself and its tools, without those that are off.
func (s *Service) Tools(ctx context.Context, g *connection.Grant, id uuid.UUID) (about string, tools []Offer, err error) {
	m, err := s.usable(ctx, g, id)
	if err != nil {
		return "", nil, err
	}
	m = s.fresh(ctx, m)
	for _, t := range m.Tools {
		if rule := m.rule(t); rule != Off {
			tools = append(tools, Offer{t.Name, t.Description, rule, t.InputSchema})
		}
	}
	return m.Instructions, tools, nil
}

// Named returns a server of the owner of a grant by its name, for a request to use it.
func (s *Service) Named(ctx context.Context, g *connection.Grant, name string) (core.Ref, error) {
	rows, err := s.Repo.List(ctx, &g.Connection.OwnerID)
	if err != nil {
		return core.Ref{}, err
	}
	for i := range rows {
		if strings.EqualFold(rows[i].Name, strings.TrimSpace(name)) || rows[i].ID.String() == name {
			return rows[i].ref(), nil
		}
	}
	return core.Ref{}, core.ErrNotFound
}

// ForAgent returns what an agent needs for the servers that it gets, if it may have them.
func (s *Service) ForAgent(ctx context.Context, g *connection.Grant, ids []uuid.UUID) ([]ai.MCP, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if s.URL == "" {
		return nil, core.Conflict("mcp_unreachable", "Di workspace Lokal, agent belum bisa memakai pusat MCP, karena server tidak punya alamat ke komputer ini")
	}
	list := []ai.MCP{}
	for _, id := range ids {
		m, err := s.usable(ctx, g, id)
		if err != nil {
			return nil, err
		}
		if m.Status == StatusLoginNeeded {
			return nil, core.Conflict("mcp_login_needed", "MCP "+m.Name+" perlu login dulu di halaman Koneksi MCP")
		}
		if !slices.ContainsFunc(list, func(other ai.MCP) bool { return other.ID == id }) {
			list = append(list, ai.MCP{Ref: m.ref(), Command: m.command(), URL: s.URL + AgentPath + id.String()})
		}
	}
	return list, nil
}
