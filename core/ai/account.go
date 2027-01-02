package ai

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/core/terminal"
)

// Service keeps the accounts and runs their programs.
type Service struct {
	repo      Repository
	servers   *server.Service
	terminals *terminal.Service
	audit     *audit.Service
	events    *core.Events

	// Set before serving requests.
	chats  func(ctx context.Context) (map[uuid.UUID][]core.Ref, error)
	queued func(ctx context.Context) (map[uuid.UUID]int, error)
	onRun  []func(ctx context.Context, r *RunRecord)
	// references may be nil.
	references func(ctx context.Context, chatID uuid.UUID) ([]connection.Reference, error)
	// onSkills may be nil.
	onSkills func(ctx context.Context, r *RunRecord, got []string, wrote []Skill) string

	ctx context.Context // ends at shutdown; set by Start

	mu       sync.Mutex
	checking map[uuid.UUID]*sync.Mutex // by server
	asked    map[uuid.UUID]time.Time   // when Claude Code was asked for the limits, by account
	watching map[uuid.UUID]bool        // servers with runs
	followed map[uuid.UUID]*follower   // by run
	logins   map[uuid.UUID]*Login
	installs map[uuid.UUID]uuid.UUID // server by session that installs a program there
	changed  chan struct{}           // closed when a run changes
}

// New makes the service.
func New(repo Repository, servers *server.Service, terminals *terminal.Service, audit *audit.Service, events *core.Events) *Service {
	return &Service{repo: repo, servers: servers, terminals: terminals, audit: audit, events: events,
		chats:    func(context.Context) (map[uuid.UUID][]core.Ref, error) { return nil, nil },
		queued:   func(context.Context) (map[uuid.UUID]int, error) { return nil, nil },
		ctx:      context.Background(),
		checking: map[uuid.UUID]*sync.Mutex{}, asked: map[uuid.UUID]time.Time{}, watching: map[uuid.UUID]bool{}, followed: map[uuid.UUID]*follower{}, logins: map[uuid.UUID]*Login{},
		installs: map[uuid.UUID]uuid.UUID{}, changed: make(chan struct{})}
}

// Chats sets what tells which connections say that their chat uses an account.
func (s *Service) Chats(f func(ctx context.Context) (map[uuid.UUID][]core.Ref, error)) { s.chats = f }

// Queued sets what counts the tasks that wait for each account.
func (s *Service) Queued(f func(ctx context.Context) (map[uuid.UUID]int, error)) { s.queued = f }

// References sets what returns the references of the project of a chat, for its agents.
func (s *Service) References(f func(ctx context.Context, chatID uuid.UUID) ([]connection.Reference, error)) {
	s.references = f
}

// OnSkills sets what takes the skills that an agent of an AI wrote, and returns a sentence
// about them for its leader. got are the names of those that it was given.
func (s *Service) OnSkills(f func(ctx context.Context, r *RunRecord, got []string, wrote []Skill) string) {
	s.onSkills = f
}

// OnRun registers what is told of a run when its state changes, a turn ends, or it ends.
func (s *Service) OnRun(f func(ctx context.Context, r *RunRecord)) { s.onRun = append(s.onRun, f) }

// Viewer is the user who asks, or whose connection does.
type Viewer struct {
	ID          uuid.UUID
	Permissions permission.Set
}

// CanManage reports whether the viewer may change, log in, and delete an account.
func (v Viewer) CanManage(a *AccountRecord) bool {
	return v.Permissions.Has(permission.SettingsManage) || a.OwnerID != nil && *a.OwnerID == v.ID && v.Permissions.Has(permission.SessionControl)
}

// CanUse reports whether the viewer may start sessions with an account. The settings
// permission does not give a personal account of somebody else.
func (v Viewer) CanUse(a *AccountRecord) bool {
	if !v.Permissions.Has(permission.SessionControl) {
		return false
	}
	if a.OwnerID == nil {
		return a.Kind == KindAPIKey || v.Permissions.Has(permission.SettingsManage)
	}
	return *a.OwnerID == v.ID
}

var (
	errForbidden = core.NewError(http.StatusForbidden, "forbidden", "Akun ini milik orang lain")
	errNoLabel   = core.NewError(http.StatusBadRequest, "validation_error", "Label tidak boleh kosong")
	errManaged   = conflict("managed_by_computer", "Profil ini diatur di aplikasi Jentera di komputernya. Ubah di sana, di halaman Komputer ini")
	errBuiltin   = conflict("builtin_account", "Login bawaan mesin tidak diubah oleh Jentera. Ubah langsung di mesinnya")
	errName      = conflict("name_taken", "Label itu sudah dipakai untuk akun lain dari penyedia yang sama")
)

// AccountServer is an account on a server, as the API shows it.
type AccountServer struct {
	Server       core.Ref   `json:"server"`
	Priority     int        `json:"priority"` // among the accounts of the server, from 1
	Status       string     `json:"status"`
	Email        *string    `json:"email"`
	Method       *string    `json:"method"`
	ExpiresAt    *time.Time `json:"expires_at"`
	KeyLast4     *string    `json:"key_last4"`
	InstalledBy  *core.Ref  `json:"installed_by"`
	InstalledAt  *time.Time `json:"installed_at"`
	CheckedAt    *time.Time `json:"checked_at"`
	TokenCommand *string    `json:"token_command"`
}

// Account is an account as the API shows it.
type Account struct {
	ID              uuid.UUID        `json:"id"`
	Provider        string           `json:"provider"`
	Label           string           `json:"label"`
	Email           string           `json:"email"`
	Kind            string           `json:"kind"`
	Note            string           `json:"note"`
	AskFirst        bool             `json:"ask_first"`
	Machine         *core.Ref        `json:"machine"`
	Managed         bool             `json:"managed"` // by the machine, not here
	Plan            *string          `json:"plan"`
	Owner           *core.Ref        `json:"owner"`
	CanManage       *bool            `json:"can_manage,omitempty"` // nil in events
	CanUse          *bool            `json:"can_use,omitempty"`
	MaxSessions     int              `json:"max_sessions"`
	Models          []Model          `json:"models"`
	DefaultModel    *string          `json:"default_model"`
	Servers         []*AccountServer `json:"servers"`
	Active          []*Run           `json:"active"`
	Queued          int              `json:"queued"`
	ChatConnections []core.Ref       `json:"chat_connections"`
	Limits          *Limits          `json:"limits"`
	Today           *Usage           `json:"today"`
	CreatedAt       time.Time        `json:"created_at"`
}

// status is the status of an install at this moment.
func (s *Service) status(i *InstallRecord) string {
	if !s.servers.Connected(i.ServerID) {
		return Disconnected
	}
	return i.Status
}

// tokenCommand is for a person who wants to use the token of a Claude subscription. They
// run it as themselves, so the token does not pass through Jentera.
func tokenCommand(a *AccountRecord, i *InstallRecord) *string {
	if a.Provider != Claude || a.MachineID != nil || a.Kind == KindAPIKey || i.ServerPlatform != server.PlatformLinux {
		return nil
	}
	script := `umask 077; PATH="$HOME/.local/bin:$HOME/bin:$PATH"; d="$HOME/.jentera/ai/` + a.ID.String() + `"; mkdir -p "$d" && claude setup-token && ` +
		`printf "\nTempel token tadi di sini: " && stty -echo && read -r t; stty echo; [ -n "$t" ] && printf %s "$t" > "$d/token" && rm -f "$d/key" && printf "\nTersimpan. Tekan Cek status di Jentera.\n"`
	command := "sudo -u " + i.ServerUsername + " -H sh -c " + server.Quote(script)
	return &command
}

func (s *Service) views(ctx context.Context, viewer *Viewer, rows []AccountRecord) ([]*Account, error) {
	active := true
	installs, err := s.repo.Installs(ctx, uuid.Nil, uuid.Nil)
	if err != nil {
		return nil, err
	}
	runs, err := s.repo.Runs(ctx, RunFilter{Active: &active}, 1000)
	if err != nil {
		return nil, err
	}
	usage, err := s.repo.Usage(ctx, time.Now().Add(-24*time.Hour))
	if err != nil {
		return nil, err
	}
	chats, err := s.chats(ctx)
	if err != nil {
		return nil, err
	}
	queued, err := s.queued(ctx)
	if err != nil {
		return nil, err
	}
	ranks, enabled := make([]int, len(installs)), map[uuid.UUID]int{}
	for i := range installs { // by priority
		if installs[i].Enabled {
			enabled[installs[i].ServerID]++
			ranks[i] = enabled[installs[i].ServerID]
		}
	}
	views := make([]*Account, len(rows))
	for n := range rows {
		a := &rows[n]
		v := &Account{ID: a.ID, Provider: a.Provider, Label: a.Label, Email: a.Email, Kind: a.Kind, Note: a.Note, AskFirst: a.AskFirst, Managed: a.ProfileID != nil, Plan: a.Plan, Owner: core.RefOf(a.OwnerID, a.OwnerName),
			MaxSessions: a.MaxSessions, Models: a.Models, DefaultModel: a.DefaultModel, Servers: []*AccountServer{}, Active: []*Run{}, Queued: queued[a.ID],
			ChatConnections: append([]core.Ref{}, chats[a.ID]...), Limits: a.Limits, CreatedAt: a.CreatedAt}
		if viewer != nil {
			manage, use := viewer.CanManage(a), viewer.CanUse(a)
			v.CanManage, v.CanUse = &manage, &use
		}
		for k := range installs {
			i := &installs[k]
			if i.AccountID != a.ID {
				continue
			}
			if a.MachineID != nil {
				v.Machine = &core.Ref{ID: i.ServerID, Name: i.ServerName}
			}
			if !i.Enabled {
				continue
			}
			v.Servers = append(v.Servers, &AccountServer{Server: core.Ref{ID: i.ServerID, Name: i.ServerName}, Priority: ranks[k], Status: s.status(i), Email: i.Email, Method: i.Method,
				ExpiresAt: i.ExpiresAt, KeyLast4: i.KeyLast4, InstalledBy: core.RefOf(i.InstalledByID, i.InstalledByName), InstalledAt: i.InstalledAt, CheckedAt: i.CheckedAt,
				TokenCommand: tokenCommand(a, i)})
		}
		for k := range runs {
			if runs[k].AccountID == a.ID && runs[k].SessionID != nil {
				v.Active = append(v.Active, ViewRun(&runs[k]))
			}
		}
		v.Today = Sum(usage, func(r *RunRecord) bool { return r.AccountID == a.ID })
		views[n] = v
	}
	return views, nil
}

// List returns every account.
func (s *Service) List(ctx context.Context, v Viewer) ([]*Account, error) {
	rows, err := s.repo.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	return s.views(ctx, &v, rows)
}

// Get returns one account.
func (s *Service) Get(ctx context.Context, v Viewer, id uuid.UUID) (*Account, error) {
	row, err := s.repo.Account(ctx, id)
	if err != nil {
		return nil, err
	}
	views, err := s.views(ctx, &v, []AccountRecord{*row})
	if err != nil {
		return nil, err
	}
	return views[0], nil
}

// Name returns the label of an account.
func (s *Service) Name(ctx context.Context, id uuid.UUID) (string, error) {
	row, err := s.repo.Account(ctx, id)
	if err != nil {
		return "", err
	}
	return row.Label, nil
}

// Changed shows an account again to everybody.
func (s *Service) Changed(ctx context.Context, id uuid.UUID) {
	row, err := s.repo.Account(ctx, id)
	if err != nil {
		return // deleted meanwhile
	}
	if views, err := s.views(ctx, nil, []AccountRecord{*row}); err == nil {
		s.events.Publish(core.Event{Type: "ai_account.updated", Data: views[0], Permission: permission.SessionRead})
	}
}

func (s *Service) record(ctx context.Context, action string, a *AccountRecord, details map[string]any) {
	if details == nil {
		details = map[string]any{}
	}
	details["account_id"], details["account"] = a.ID, a.Label
	s.audit.Record(ctx, audit.Entry{Action: action, Details: details})
}

// AccountInput is a new account.
type AccountInput struct {
	Provider    string
	Label       string
	Email       string
	Kind        string
	Note        string
	AskFirst    bool
	MaxSessions int
	ServerIDs   []uuid.UUID
}

// Create adds an account. It has no login yet.
func (s *Service) Create(ctx context.Context, v Viewer, in AccountInput) (*Account, error) {
	if in.Kind == "" {
		in.Kind = KindSubscription
	}
	need := permission.SessionControl
	if in.Kind == KindAPIKey {
		need = permission.SettingsManage
	}
	if !v.Permissions.Has(need) {
		return nil, core.NewError(http.StatusForbidden, "forbidden", "Kamu tidak punya izin untuk ini")
	}
	row := &AccountRecord{ID: core.NewID(), Provider: in.Provider, Label: strings.TrimSpace(in.Label), Email: strings.TrimSpace(in.Email), Kind: in.Kind, Note: strings.TrimSpace(in.Note), AskFirst: in.AskFirst,
		MaxSessions: max(in.MaxSessions, 1), Models: []Model{}, CreatedAt: time.Now()}
	if row.Label == "" {
		return nil, errNoLabel
	}
	if in.Kind != KindAPIKey {
		actor := core.Actor(ctx)
		row.OwnerID, row.OwnerName = &actor.ID, &actor.Name
	}
	if err := s.knownServers(ctx, in.ServerIDs); err != nil {
		return nil, err
	}
	if err := s.repo.CreateAccount(ctx, row); err != nil {
		return nil, taken(err)
	}
	if err := s.repo.SetServers(ctx, row.ID, in.ServerIDs); err != nil {
		return nil, err
	}
	s.record(ctx, "ai_account.create", row, map[string]any{"provider": row.Provider, "kind": row.Kind, "server_ids": in.ServerIDs})
	s.checkSoon(row.ID)
	s.Changed(ctx, row.ID)
	return s.Get(ctx, v, row.ID)
}

func taken(err error) error {
	if errors.Is(err, core.ErrDuplicate) {
		return errName
	}
	return err
}

func (s *Service) knownServers(ctx context.Context, ids []uuid.UUID) error {
	for _, id := range ids {
		if _, err := s.servers.Name(ctx, id); errors.Is(err, core.ErrNotFound) {
			return core.NewError(http.StatusBadRequest, "validation_error", "Server itu tidak ada")
		} else if err != nil {
			return err
		}
	}
	return nil
}

// AccountChange is a change of an account; nil fields stay as they are.
type AccountChange struct {
	Label        *string
	Email        *string
	Note         *string
	AskFirst     *bool
	MaxSessions  *int
	ServerIDs    *[]uuid.UUID
	Models       *[]Model
	DefaultModel **string
}

// own returns an account that the viewer may change.
func (s *Service) own(ctx context.Context, v Viewer, id uuid.UUID) (*AccountRecord, error) {
	row, err := s.repo.Account(ctx, id)
	if err != nil {
		return nil, err
	}
	if !v.CanManage(row) {
		return nil, errForbidden
	}
	return row, nil
}

// Update changes an account. Runs go on as they were started.
func (s *Service) Update(ctx context.Context, v Viewer, id uuid.UUID, change AccountChange) (*Account, error) {
	row, err := s.own(ctx, v, id)
	if err != nil {
		return nil, err
	}
	if row.ProfileID != nil && (change.Label != nil || change.Email != nil || change.Note != nil || change.AskFirst != nil || change.ServerIDs != nil) {
		return nil, errManaged
	}
	columns, details := []string{}, map[string]any{}
	set := func(name string, value any) { columns, details[name] = append(columns, name), value }
	if change.Label != nil {
		if row.Label = strings.TrimSpace(*change.Label); row.Label == "" {
			return nil, errNoLabel
		}
		set("label", row.Label)
	}
	if change.Email != nil {
		row.Email = strings.TrimSpace(*change.Email)
		set("email", row.Email)
	}
	if change.Note != nil {
		row.Note = strings.TrimSpace(*change.Note)
		set("note", row.Note)
	}
	if change.AskFirst != nil {
		row.AskFirst = *change.AskFirst
		set("ask_first", row.AskFirst)
	}
	if change.MaxSessions != nil {
		row.MaxSessions = *change.MaxSessions
		set("max_sessions", row.MaxSessions)
	}
	if change.Models != nil {
		row.Models = append([]Model{}, *change.Models...)
		for i := range row.Models {
			if row.Models[i].Efforts == nil {
				row.Models[i].Efforts = []string{}
			}
		}
		set("models", row.Models)
	}
	if change.DefaultModel != nil {
		row.DefaultModel = *change.DefaultModel
		set("default_model", row.DefaultModel)
	}
	if row.DefaultModel != nil && len(row.Models) > 0 && !slices.ContainsFunc(row.Models, func(m Model) bool { return m.ID == *row.DefaultModel }) {
		if change.DefaultModel != nil {
			return nil, core.NewError(http.StatusBadRequest, "validation_error", "Model default harus ada di daftar model akun ini")
		}
		row.DefaultModel = nil
		set("default_model", nil)
	}
	if change.ServerIDs != nil {
		if row.MachineID != nil && slices.ContainsFunc(*change.ServerIDs, func(id uuid.UUID) bool { return id != *row.MachineID }) {
			return nil, errBuiltin
		}
		if err := s.knownServers(ctx, *change.ServerIDs); err != nil {
			return nil, err
		}
	}
	if len(columns) > 0 {
		if err := s.repo.UpdateAccount(ctx, row, columns...); err != nil {
			return nil, taken(err)
		}
	}
	if change.ServerIDs != nil {
		if err := s.repo.SetServers(ctx, id, *change.ServerIDs); err != nil {
			return nil, err
		}
		details["server_ids"] = *change.ServerIDs
	}
	s.record(ctx, "ai_account.update", row, details)
	if change.Email != nil || change.ServerIDs != nil {
		if err := s.compare(ctx, row); err != nil {
			return nil, err
		}
		s.checkSoon(id)
	}
	s.Changed(ctx, id)
	return s.Get(ctx, v, id)
}

// Delete forgets an account. Its logins stay on the servers.
func (s *Service) Delete(ctx context.Context, v Viewer, id uuid.UUID) error {
	row, err := s.own(ctx, v, id)
	if err != nil {
		return err
	}
	if row.ProfileID != nil {
		// Its computer may have taken it back for good, and does not say so.
		if install, err := s.repo.Install(ctx, id, *row.MachineID); err != nil && !errors.Is(err, core.ErrNotFound) {
			return err
		} else if err == nil && install.Enabled {
			return errManaged
		}
	} else if row.Kind == KindBuiltin {
		return errBuiltin
	}
	queued, err := s.queued(ctx)
	if err != nil {
		return err
	}
	if queued[id] > 0 {
		err = ErrInUse
	} else {
		err = s.repo.DeleteAccount(ctx, id)
	}
	if errors.Is(err, ErrInUse) {
		return conflict("account_in_use", "Akun ini masih dipakai sesi atau tugas yang belum selesai")
	}
	if err != nil {
		return err
	}
	s.record(ctx, "ai_account.delete", row, nil)
	s.events.Publish(core.Event{Type: "ai_account.deleted", Data: map[string]any{"id": id}, Permission: permission.SessionRead})
	return nil
}

// ServerCLI is a program on a server, as the API shows it.
type ServerCLI struct {
	Provider       string  `json:"provider"`
	Installed      *bool   `json:"installed"`
	Version        *string `json:"version"`
	Outdated       bool    `json:"outdated"`
	MinVersion     string  `json:"min_version"`
	InstallCommand string  `json:"install_command"`
}

// ServerAccount is an account that can be used on a server.
type ServerAccount struct {
	ID        uuid.UUID `json:"id"`
	Provider  string    `json:"provider"`
	Label     string    `json:"label"`
	Kind      string    `json:"kind"`
	Note      string    `json:"note"`
	AskFirst  bool      `json:"ask_first"`
	Managed   bool      `json:"managed"`
	Enabled   bool      `json:"enabled"`
	CanManage bool      `json:"can_manage"`
	CanUse    bool      `json:"can_use"`
	Status    string    `json:"status"`
}

// ServerAI is what a server has for AI agents. The enabled accounts come first, by the
// priority they have there.
type ServerAI struct {
	CLIs            []*ServerCLI     `json:"clis"`
	Accounts        []*ServerAccount `json:"accounts"`
	DefaultCodexID  *uuid.UUID       `json:"default_codex_id"`
	DefaultClaudeID *uuid.UUID       `json:"default_claude_id"`
}

// Server returns the programs and accounts of a server.
func (s *Service) Server(ctx context.Context, v Viewer, id uuid.UUID) (*ServerAI, error) {
	srv, err := s.servers.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	programs, err := s.repo.Programs(ctx, id)
	if err != nil {
		return nil, err
	}
	installs, err := s.repo.Installs(ctx, uuid.Nil, id)
	if err != nil {
		return nil, err
	}
	accounts, err := s.repo.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	view := &ServerAI{CLIs: []*ServerCLI{}, Accounts: []*ServerAccount{}}
	for _, provider := range []string{Codex, Claude} {
		cli := &ServerCLI{Provider: provider, MinVersion: minVersion[provider], InstallCommand: installers[srv.Platform][provider]}
		for _, p := range programs {
			if p.Provider == provider {
				installed := p.Path != ""
				cli.Installed, cli.Version = &installed, text(p.Version)
				cli.Outdated = p.Version != "" && older(p.Version, minVersion[provider])
			}
		}
		view.CLIs = append(view.CLIs, cli)
	}
	add := func(a *AccountRecord, enabled bool, status string) {
		view.Accounts = append(view.Accounts, &ServerAccount{ID: a.ID, Provider: a.Provider, Label: a.Label, Kind: a.Kind, Note: a.Note, AskFirst: a.AskFirst, Managed: a.ProfileID != nil, Enabled: enabled, CanManage: v.CanManage(a), CanUse: v.CanUse(a), Status: status})
	}
	listed := map[uuid.UUID]bool{}
	for i := range installs {
		n := slices.IndexFunc(accounts, func(a AccountRecord) bool { return a.ID == installs[i].AccountID })
		if n < 0 || !installs[i].Enabled {
			continue
		}
		a := &accounts[n]
		listed[a.ID] = true
		add(a, true, s.status(&installs[i]))
		first := &view.DefaultCodexID
		if a.Provider == Claude {
			first = &view.DefaultClaudeID
		}
		if *first == nil {
			*first = &a.ID
		}
	}
	for n := range accounts {
		a := &accounts[n]
		if listed[a.ID] || a.MachineID != nil && *a.MachineID != id {
			continue
		}
		status := Unknown
		if i := slices.IndexFunc(installs, func(i InstallRecord) bool { return i.AccountID == a.ID }); i >= 0 {
			status = s.status(&installs[i])
		} else if !s.servers.Connected(id) {
			status = Disconnected
		}
		add(a, false, status)
	}
	return view, nil
}

// SetServer chooses the accounts of a server and their priority there.
func (s *Service) SetServer(ctx context.Context, v Viewer, id uuid.UUID, accountIDs []uuid.UUID) (*ServerAI, error) {
	name, err := s.servers.Name(ctx, id)
	if err != nil {
		return nil, err
	}
	installs, err := s.repo.Installs(ctx, uuid.Nil, id)
	if err != nil {
		return nil, err
	}
	was, now := []uuid.UUID{}, []uuid.UUID{}
	for _, i := range installs {
		if i.Enabled {
			was = append(was, i.AccountID)
		}
	}
	for _, a := range accountIDs {
		if !slices.Contains(now, a) {
			now = append(now, a)
		}
	}
	accounts, err := s.repo.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	managed := func(ids []uuid.UUID) []uuid.UUID {
		return slices.DeleteFunc(slices.Clone(ids), func(id uuid.UUID) bool {
			return !slices.ContainsFunc(accounts, func(a AccountRecord) bool { return a.ID == id && a.ProfileID != nil })
		})
	}
	// The profiles of a computer come first, as it wants them.
	if first := managed(was); !slices.Equal(managed(now), first) || !slices.Equal(now[:len(first)], first) {
		return nil, errManaged
	}
	touched := []uuid.UUID{}
	for _, a := range slices.Concat(was, now) {
		if slices.Contains(was, a) != slices.Contains(now, a) && !slices.Contains(touched, a) {
			touched = append(touched, a)
		}
	}
	if len(touched) == 0 { // only the order, which matters to all of them
		touched = now
	}
	for _, account := range touched {
		row, err := s.repo.Account(ctx, account)
		if errors.Is(err, core.ErrNotFound) || err == nil && row.MachineID != nil && *row.MachineID != id {
			return nil, core.NewError(http.StatusBadRequest, "validation_error", "Akun itu tidak bisa dipakai di server ini")
		}
		if err != nil {
			return nil, err
		}
		if !v.CanManage(row) {
			return nil, errForbidden
		}
	}
	if err := s.repo.SetAccounts(ctx, id, now); err != nil {
		return nil, err
	}
	s.audit.Record(ctx, audit.Entry{Action: "server.ai_accounts", Server: core.Ref{ID: id, Name: name}, Details: map[string]any{"account_ids": now}})
	for _, account := range touched {
		s.checkSoon(account)
		s.Changed(ctx, account)
	}
	return s.Server(ctx, v, id)
}

// InstallCLI opens a terminal that runs the official installer.
func (s *Service) InstallCLI(ctx context.Context, id uuid.UUID, provider string) (*terminal.Session, error) {
	srv, err := s.servers.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	installer := installers[srv.Platform][provider]
	command := []string{"/bin/sh", "-c", installer}
	if srv.Platform == server.PlatformWindows {
		command = []string{"powershell", "-ExecutionPolicy", "ByPass", "-Command", installer}
	}
	session, err := s.terminals.Create(ctx, terminal.Input{ServerID: id, Name: "Pasang " + productName[provider], Purpose: "Installer resmi " + productName[provider], Command: command})
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.installs[session.ID] = id
	s.mu.Unlock()
	if row, err := s.terminals.Get(ctx, session.ID); err == nil && row.Status == terminal.StatusEnded { // that fast
		s.SessionEnded(ctx, session.ID)
	}
	s.audit.Record(ctx, audit.Entry{Action: "server.ai_install", Server: core.Ref{ID: id, Name: srv.Name}, Session: core.Ref{ID: session.ID, Name: session.Name}, Details: map[string]any{"provider": provider, "command": installer}})
	return session, nil
}

// SessionEnded looks at a server again after an installer ran there.
func (s *Service) SessionEnded(_ context.Context, sessionID uuid.UUID) {
	s.mu.Lock()
	id, ok := s.installs[sessionID]
	delete(s.installs, sessionID)
	s.mu.Unlock()
	if ok {
		core.Background.Go("Looking at a server after an install failed", func() { s.Connected(s.ctx, id) })
	}
}
