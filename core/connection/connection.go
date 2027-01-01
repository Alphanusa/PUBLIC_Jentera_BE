// Package connection knows the AI apps that users connected, what each may do, and the
// chats and projects they report. How an app proves which connection it is, is not
// decided here.
package connection

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/permission"
)

// Owners tells what a user may do now, also when they are not logged in.
type Owners interface {
	Permissions(ctx context.Context, userID uuid.UUID) (permission.Set, error)
}

// NameFunc returns the name of an object, or core.ErrNotFound.
type NameFunc func(ctx context.Context, id uuid.UUID) (string, error)

// OwnNameFunc is a NameFunc for objects that belong to one user, and are not there for
// others.
type OwnNameFunc func(ctx context.Context, ownerID, id uuid.UUID) (string, error)

func (f OwnNameFunc) of(ownerID uuid.UUID) NameFunc {
	return func(ctx context.Context, id uuid.UUID) (string, error) { return f(ctx, ownerID, id) }
}

// Service keeps the connections.
type Service struct {
	repo     Repository
	owners   Owners
	servers  NameFunc
	accounts NameFunc
	mcps     OwnNameFunc
	audit    *audit.Service
	events   *core.Events

	revoked  []func(ctx context.Context, id uuid.UUID)
	renamed  []func(ctx context.Context)
	handover func(ctx context.Context, sessionID, chatID uuid.UUID) error
	asked    func(ctx context.Context, ownerID uuid.UUID, r *AccessRequest)
	answered func(ctx context.Context, r *AccessRequest) error
}

func New(repo Repository, owners Owners, servers NameFunc, audit *audit.Service, events *core.Events) *Service {
	return &Service{repo: repo, owners: owners, servers: servers, audit: audit, events: events,
		accounts: func(context.Context, uuid.UUID) (string, error) { return "", core.ErrNotFound },
		mcps:     func(context.Context, uuid.UUID, uuid.UUID) (string, error) { return "", core.ErrNotFound }}
}

// Accounts sets where the names of AI accounts come from. Like every On function below,
// it is called before serving requests.
func (s *Service) Accounts(name NameFunc) { s.accounts = name }

// MCPs sets where the names of the MCP servers of the hub come from.
func (s *Service) MCPs(name OwnNameFunc) { s.mcps = name }

// OnRevoked registers f for connections that a user or the app itself ended.
func (s *Service) OnRevoked(f func(ctx context.Context, id uuid.UUID)) {
	s.revoked = append(s.revoked, f)
}

// OnRenamed registers f for changed names of connections, chats, and projects.
func (s *Service) OnRenamed(f func(ctx context.Context)) { s.renamed = append(s.renamed, f) }

// OnHandover registers what gives a session that a user holds to a chat.
func (s *Service) OnHandover(f func(ctx context.Context, sessionID, chatID uuid.UUID) error) {
	s.handover = f
}

// OnAsked registers what tells the owner of a connection about a new access request.
func (s *Service) OnAsked(f func(ctx context.Context, ownerID uuid.UUID, r *AccessRequest)) {
	s.asked = f
}

// OnPauseAnswered registers what acts on the answer to a KindMCPPause.
func (s *Service) OnPauseAnswered(f func(ctx context.Context, r *AccessRequest) error) {
	s.answered = f
}

// AccessView is an Access with names.
type AccessView struct {
	AllServers   bool       `json:"all_servers"`
	Servers      []core.Ref `json:"servers"`
	Folders      []string   `json:"folders"`
	Capabilities []string   `json:"capabilities"`
	AllAccounts  bool       `json:"all_accounts"`
	Accounts     []core.Ref `json:"accounts"`
	AllMCPs      bool       `json:"all_mcps"`
	MCPs         []core.Ref `json:"mcps"`
	AllRepos     bool       `json:"all_repos"`
	Repos        []string   `json:"repos"`
}

// Connection is a connection as the API shows it.
type Connection struct {
	ID             uuid.UUID  `json:"id"`
	App            App        `json:"app"`
	Label          string     `json:"label"`
	Owner          core.Ref   `json:"owner"`
	Status         string     `json:"status"`
	Access         AccessView `json:"access"`
	ChatAccount    *core.Ref  `json:"chat_account"`
	Chats          int        `json:"chats"`
	ActiveSessions int        `json:"active_sessions"`
	LastUsedAt     *time.Time `json:"last_used_at"`
	CreatedAt      time.Time  `json:"created_at"`
}

// Request is an app that wants to connect, which the user has to decide about.
type Request struct {
	ID  uuid.UUID `json:"id"`
	App App       `json:"app"`
	// CallbackHost is where the user goes afterwards. CallbackLocal is an app on their own
	// computer, whose name nothing proves.
	CallbackHost  string        `json:"callback_host"`
	CallbackLocal bool          `json:"callback_local"`
	Existing      []*Connection `json:"existing"`
	ExpiresAt     time.Time     `json:"expires_at"`
}

// named returns the objects that still exist.
func named(ctx context.Context, name NameFunc, ids []uuid.UUID) ([]core.Ref, error) {
	refs := []core.Ref{}
	for _, id := range ids {
		n, err := name(ctx, id)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		refs = append(refs, core.Ref{ID: id, Name: n})
	}
	return refs, nil
}

func (s *Service) view(ctx context.Context, row *Record) (*Connection, error) {
	v := &Connection{ID: row.ID, App: row.App, Label: row.Label, Owner: core.Ref{ID: row.OwnerID, Name: row.OwnerName}, Status: "active",
		Access: AccessView{AllServers: row.Access.AllServers, Folders: row.Access.Folders, Capabilities: row.Access.Capabilities, AllAccounts: row.Access.AllAccounts, AllMCPs: row.Access.AllMCPs,
			AllRepos: row.Access.AllRepos, Repos: append([]string{}, row.Access.Repos...)},
		Chats: row.Chats, ActiveSessions: row.ActiveSessions, LastUsedAt: row.LastUsedAt, CreatedAt: row.CreatedAt}
	perms, err := s.owners.Permissions(ctx, row.OwnerID)
	if err != nil {
		return nil, err
	}
	if !perms.Has(permission.MCPManage) {
		v.Status = "blocked"
	}
	if v.Access.Servers, err = named(ctx, s.servers, row.Access.ServerIDs); err != nil {
		return nil, err
	}
	if v.Access.Accounts, err = named(ctx, s.accounts, row.Access.AccountIDs); err != nil {
		return nil, err
	}
	if v.Access.MCPs, err = named(ctx, s.mcps.of(row.OwnerID), row.Access.MCPIDs); err != nil {
		return nil, err
	}
	if row.ChatAccountID != nil {
		account, err := named(ctx, s.accounts, []uuid.UUID{*row.ChatAccountID})
		if err != nil {
			return nil, err
		}
		if len(account) == 1 {
			v.ChatAccount = &account[0]
		}
	}
	return v, nil
}

func (s *Service) views(ctx context.Context, rows []Record) ([]*Connection, error) {
	views := make([]*Connection, len(rows))
	for i := range rows {
		var err error
		if views[i], err = s.view(ctx, &rows[i]); err != nil {
			return nil, err
		}
	}
	return views, nil
}

func (s *Service) changed(kind string, id uuid.UUID) {
	s.events.Publish(core.Event{Type: kind, Data: map[string]uuid.UUID{"id": id}, Permission: permission.MCPManage})
}

func (s *Service) renames(ctx context.Context) {
	for _, f := range s.renamed {
		f(ctx)
	}
}

// Viewer is the logged-in user who looks at connections: their own, or everyone's.
type Viewer struct {
	ID    uuid.UUID
	Admin bool
}

func (v Viewer) owner() *uuid.UUID {
	if v.Admin {
		return nil
	}
	return &v.ID
}

func (s *Service) find(ctx context.Context, viewer Viewer, id uuid.UUID) (*Record, error) {
	row, err := s.repo.Find(ctx, id)
	if err == nil && !viewer.Admin && row.OwnerID != viewer.ID {
		return nil, core.ErrNotFound
	}
	return row, err
}

func (s *Service) List(ctx context.Context, viewer Viewer) ([]*Connection, error) {
	rows, err := s.repo.List(ctx, viewer.owner())
	if err != nil {
		return nil, err
	}
	return s.views(ctx, rows)
}

func (s *Service) Get(ctx context.Context, viewer Viewer, id uuid.UUID) (*Connection, error) {
	row, err := s.find(ctx, viewer, id)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, row)
}

// Existing returns the user's own connections of the same app.
func (s *Service) Existing(ctx context.Context, userID uuid.UUID, app App) ([]*Connection, error) {
	rows, err := s.repo.List(ctx, &userID)
	if err != nil {
		return nil, err
	}
	var same []Record
	for _, row := range rows {
		if row.App == app {
			same = append(same, row)
		}
	}
	return s.views(ctx, same)
}

func (s *Service) checked(ctx context.Context, ownerID uuid.UUID, access Access) (Access, error) {
	access, err := access.clean()
	if err != nil {
		return access, err
	}
	for _, list := range []struct {
		name NameFunc
		ids  []uuid.UUID
	}{{s.servers, access.ServerIDs}, {s.accounts, access.AccountIDs}, {s.mcps.of(ownerID), access.MCPIDs}} {
		refs, err := named(ctx, list.name, list.ids)
		if err != nil {
			return access, err
		}
		if len(refs) != len(list.ids) {
			return access, core.NewError(http.StatusBadRequest, "unknown_choice", "Server, akun AI, atau MCP yang dipilih sudah tidak ada")
		}
	}
	return access, nil
}

// Approve makes a connection for the app in the name of the user in ctx, or gives an
// existing one of theirs a new access and client.
func (s *Service) Approve(ctx context.Context, clientID string, app App, existing *uuid.UUID, label string, access Access) (*Record, error) {
	user := core.Actor(ctx)
	access, err := s.checked(ctx, user.ID, access)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		row, err := s.repo.Find(ctx, *existing)
		if err != nil {
			return nil, err
		}
		if row.OwnerID != user.ID || row.App != app {
			return nil, core.ErrNotFound
		}
		row.ClientID, row.Access = clientID, access
		if label = strings.TrimSpace(label); label != "" {
			row.Label = label
		}
		if err := s.repo.Update(ctx, row, "client_id", "access", "label"); err != nil {
			return nil, err
		}
		s.record(ctx, "connection.update", row, map[string]any{"access": access, "reconnected": true})
		s.changed("connection.updated", row.ID)
		s.renames(ctx)
		return row, nil
	}
	if label = strings.TrimSpace(label); label == "" {
		label = app.Name
	}
	row := &Record{ID: core.NewID(), ClientID: clientID, App: app, OwnerID: user.ID, OwnerName: user.Name, Label: label, Access: access, CreatedAt: time.Now()}
	if err := s.repo.Create(ctx, row); err != nil {
		return nil, err
	}
	s.record(ctx, "connection.create", row, map[string]any{"access": access, "app": app})
	s.changed("connection.updated", row.ID)
	return row, nil
}

func (s *Service) record(ctx context.Context, action string, row *Record, details map[string]any) {
	details["connection"] = core.Ref{ID: row.ID, Name: row.Label}
	s.audit.Record(ctx, audit.Entry{Action: action, Details: details})
}

// Change holds the fields to change; nil leaves one as it is.
type Change struct {
	Label  *string
	Access *Access
	// ChatAccountID points to a nil id to clear it.
	ChatAccountID **uuid.UUID
}

func (s *Service) Update(ctx context.Context, viewer Viewer, id uuid.UUID, change Change) (*Connection, error) {
	row, err := s.find(ctx, viewer, id)
	if err != nil {
		return nil, err
	}
	var columns []string
	details := map[string]any{}
	renamed := false
	if change.Label != nil && *change.Label != row.Label {
		details["label"] = *change.Label
		row.Label, renamed, columns = *change.Label, true, append(columns, "label")
	}
	if change.Access != nil {
		if row.Access, err = s.checked(ctx, row.OwnerID, *change.Access); err != nil {
			return nil, err
		}
		details["access"], columns = row.Access, append(columns, "access")
	}
	if change.ChatAccountID != nil {
		if *change.ChatAccountID != nil {
			if _, err := s.accounts(ctx, **change.ChatAccountID); err != nil {
				return nil, err
			}
		}
		row.ChatAccountID, columns = *change.ChatAccountID, append(columns, "chat_account_id")
		details["chat_account_id"] = row.ChatAccountID
	}
	if len(columns) > 0 {
		if err := s.repo.Update(ctx, row, columns...); err != nil {
			return nil, err
		}
		s.record(ctx, "connection.update", row, details)
		s.changed("connection.updated", id)
	}
	if renamed {
		s.renames(ctx)
	}
	return s.view(ctx, row)
}

// Revoke ends a connection in the name of a user and returns how many of its sessions
// go on without it.
func (s *Service) Revoke(ctx context.Context, viewer Viewer, id uuid.UUID) (activeSessions int, err error) {
	row, err := s.find(ctx, viewer, id)
	if err != nil {
		return 0, err
	}
	return row.ActiveSessions, s.revoke(ctx, row, "")
}

// Disconnect ends a connection because its app asked for that.
func (s *Service) Disconnect(ctx context.Context, id uuid.UUID) error {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return err
	}
	return s.revoke(core.WithActor(ctx, core.Ref{ID: row.OwnerID, Name: row.OwnerName}), row, "app")
}

func (s *Service) revoke(ctx context.Context, row *Record, by string) error {
	ok, err := s.repo.Revoke(ctx, row.ID, time.Now())
	if err != nil || !ok {
		return err
	}
	// Ended: the rest must not depend on the request any more.
	ctx = context.WithoutCancel(ctx)
	for _, f := range s.revoked {
		f(ctx, row.ID)
	}
	details := map[string]any{"active_sessions": row.ActiveSessions}
	if by != "" {
		details["by"] = by
	}
	s.record(ctx, "connection.revoke", row, details)
	s.changed("connection.deleted", row.ID)
	return nil
}

// Leaked records that a used token of a connection was tried again. The caller has
// already withdrawn every token.
func (s *Service) Leaked(ctx context.Context, id uuid.UUID) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return
	}
	slog.Warn("A used token of a connection was tried again; its app must be approved again", "connection_id", id)
	details := map[string]any{"connection": core.Ref{ID: row.ID, Name: row.Label}}
	s.audit.Record(ctx, audit.Entry{Action: "connection.token_reuse", Outcome: audit.Denied, Actor: core.Ref{ID: row.OwnerID, Name: row.OwnerName}, Details: details})
	s.changed("connection.updated", id)
}

// usedEvery is how often the time of the last use is stored.
const usedEvery = time.Minute

// Grant returns what a connection may do now. Every request asks again, so a change of
// the access or of the owner's permissions counts at once.
func (s *Service) Grant(ctx context.Context, id uuid.UUID) (*Grant, error) {
	grant, err := s.Look(ctx, id)
	if err != nil {
		return nil, err
	}
	if now, used := time.Now(), grant.Connection.LastUsedAt; used == nil || now.Sub(*used) > usedEvery {
		if err := s.repo.Used(ctx, id, now); err != nil {
			return nil, err
		}
		s.changed("connection.updated", id)
	}
	return grant, nil
}

// Look is Grant for Jentera itself, which goes on with the tasks of a connection whose
// app is not there.
func (s *Service) Look(ctx context.Context, id uuid.UUID) (*Grant, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	perms, err := s.owners.Permissions(ctx, row.OwnerID)
	if err != nil {
		return nil, err
	}
	return &Grant{Connection: *row, Owner: perms}, nil
}

// HasOwner reports whether the user owns a connection, so that their permissions must
// stay known after their last login.
func (s *Service) HasOwner(ctx context.Context, userID uuid.UUID) (bool, error) {
	rows, err := s.repo.List(ctx, &userID)
	return len(rows) > 0, err
}
