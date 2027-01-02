package terminal

import (
	"context"
	"net/http"
	"sync"
	"time"

	"log/slog"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/approval"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/recording"
	"github.com/alphanusa/public_jentera_be/core/server"
)

// keepEnded is how long the output of an ended session stays in memory.
const keepEnded = time.Hour

// Repository is the storage this service uses; *Repository satisfies it.
type Repository interface {
	Find(ctx context.Context, id uuid.UUID) (*Record, error)
	Unfinished(ctx context.Context) ([]Record, error)
	Create(ctx context.Context, session *Record) error
	Save(ctx context.Context, session *Record) error
}

// Servers opens SSH connections; the server module's Service satisfies it.
type Servers interface {
	// ID returns the id of this Jentera.
	ID() uuid.UUID
	// Name returns the server's name, or core.ErrNotFound.
	Name(ctx context.Context, id uuid.UUID) (string, error)
	Dial(ctx context.Context, id uuid.UUID) (*server.Conn, error)
	Changed(ctx context.Context, id uuid.UUID)
}

// Service runs the terminals. They belong to this process, not to a browser.
type Service struct {
	repo         Repository
	servers      Servers
	audit        *audit.Service
	events       *core.Events
	recordings   *recording.Service
	maxPerServer int
	ctx          context.Context

	mu        sync.Mutex
	terminals map[uuid.UUID]*Terminal
	opening   map[uuid.UUID]int // sessions being created, per server

	agents  func(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]any, error)
	halting func(ctx context.Context)
	ended   func(ctx context.Context, id uuid.UUID)
	handed  func(ctx context.Context, id, connectionID, chatID uuid.UUID)
}

func New(repo Repository, servers Servers, audit *audit.Service, events *core.Events, recordings *recording.Service, maxPerServer int) *Service {
	return &Service{repo: repo, servers: servers, audit: audit, events: events, recordings: recordings, maxPerServer: maxPerServer, ctx: context.Background(),
		terminals: map[uuid.UUID]*Terminal{}, opening: map[uuid.UUID]int{},
		agents:  func(context.Context, []uuid.UUID) (map[uuid.UUID]any, error) { return nil, nil },
		halting: func(context.Context) {},
		ended:   func(context.Context, uuid.UUID) {}}
}

// OnAgents sets what tells which AI agent runs in a session. Like OnHalted, it is called
// before serving requests.
func (s *Service) OnAgents(f func(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]any, error)) {
	s.agents = f
}

// OnEnded sets what is told of a session that ended.
func (s *Service) OnEnded(f func(ctx context.Context, id uuid.UUID)) { s.ended = f }

type control struct {
	Holder *core.Ref  `json:"holder"`
	Kind   *string    `json:"kind"`
	Since  *time.Time `json:"since"`
	Local  bool       `json:"local"`
}

// Session is a terminal as the API shows it.
type Session struct {
	ID               uuid.UUID  `json:"id"`
	Server           core.Ref   `json:"server"`
	Name             string     `json:"name"`
	Purpose          string     `json:"purpose"`
	WorkingDirectory string     `json:"working_directory"`
	Origin           string     `json:"origin"`
	Status           string     `json:"status"`
	EndedReason      *string    `json:"ended_reason"`
	Persistent       bool       `json:"persistent"`
	Cols             int        `json:"cols"`
	Rows             int        `json:"rows"`
	Control          control    `json:"control"`
	Connection       *core.Ref  `json:"connection"`
	Chat             *core.Ref  `json:"chat"`
	Project          *core.Ref  `json:"project"`
	Agent            any        `json:"agent"`
	Recording        bool       `json:"recording"`
	CreatedBy        core.Ref   `json:"created_by"`
	CreatedAt        time.Time  `json:"created_at"`
	LastActivityAt   time.Time  `json:"last_activity_at"`
	EndedAt          *time.Time `json:"ended_at"`
}

// Ref names the session.
func (s *Session) Ref() core.Ref { return core.Ref{ID: s.ID, Name: s.Name} }

func view(row *Record) *Session {
	origin := OriginManual
	if row.ConnectionID != nil {
		origin = OriginAI
	}
	return &Session{ID: row.ID, Server: core.Ref{ID: row.ServerID, Name: row.ServerName}, Name: row.Name, Purpose: row.Purpose,
		WorkingDirectory: row.WorkingDirectory, Origin: origin, Status: row.Status, EndedReason: row.EndedReason, Persistent: row.Persistent,
		Cols: row.Cols, Rows: row.Rows, Control: control{core.RefOf(row.ControlID, row.ControlName), row.ControlKind, row.ControlSince, row.ControlLocal}, Recording: row.Recording,
		Connection: core.RefOf(row.ConnectionID, row.Names.ConnectionLabel), Chat: core.RefOf(row.ChatID, row.Names.ChatLabel), Project: core.RefOf(row.Names.ProjectID, row.Names.ProjectName),
		CreatedBy: core.Ref{ID: row.CreatedByID, Name: row.CreatedByName}, CreatedAt: row.CreatedAt, LastActivityAt: row.LastActivityAt, EndedAt: row.EndedAt}
}

// Views returns stored sessions as the API shows them.
func (s *Service) Views(ctx context.Context, rows []Record) []*Session {
	sessions, ids := make([]*Session, len(rows)), make([]uuid.UUID, len(rows))
	for i := range rows {
		sessions[i], ids[i] = view(&rows[i]), rows[i].ID
	}
	agents, err := s.agents(ctx, ids)
	if err != nil { // the sessions are worth more than what runs in them
		slog.Error("Reading the agents of sessions failed", "error", err)
	}
	for _, session := range sessions {
		session.Agent = agents[session.ID]
	}
	return sessions
}

func (s *Service) view(row Record) *Session { return s.Views(s.ctx, []Record{row})[0] }

func (s *Service) publish(row *Record) {
	s.events.Publish(core.Event{Type: "session.updated", Data: s.view(*row), Permission: permission.SessionRead})
}

// Refresh reads the names of the running sessions again, or of all when id is nil, and
// shows them with their agents. It is for changes in other modules.
func (s *Service) Refresh(ctx context.Context, id *uuid.UUID) {
	s.mu.Lock()
	var running []*Terminal
	for _, t := range s.terminals {
		if id == nil || t.row.ID == *id {
			running = append(running, t)
		}
	}
	s.mu.Unlock()
	for _, t := range running {
		stored, err := s.repo.Find(ctx, t.row.ID)
		if err != nil {
			continue // deleted meanwhile
		}
		t.mu.Lock()
		t.row.Names = stored.Names
		if t.row.ControlKind != nil && *t.row.ControlKind == ControlAI && t.row.ChatID != nil && *t.row.ControlID == *t.row.ChatID && stored.Names.ChatLabel != nil {
			t.row.ControlName = stored.Names.ChatLabel
		}
		row := t.row
		t.revision++
		t.signal()
		t.mu.Unlock()
		s.publish(&row)
	}
}

// Start takes up the sessions of the previous run: those in tmux are attached again
// once their server is connected, the others are over. Call it once, before serving.
func (s *Service) Start(ctx context.Context) error {
	s.ctx = ctx
	rows, err := s.repo.Unfinished(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		t := newTerminal(s, row)
		s.mu.Lock()
		s.terminals[row.ID] = t
		s.mu.Unlock()
		if !row.Persistent {
			t.end(ctx, "backend_restarted")
			continue
		}
		t.disconnected(ctx)
		core.Background.Go("Session failed", func() { t.follow(ctx, false) })
	}
	return nil
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Session, error) {
	t, err := s.Terminal(ctx, id)
	if err != nil {
		return nil, err
	}
	return t.Session(), nil
}

// Terminal returns the session's terminal. A session that ended before this process
// started has one without output.
func (s *Service) Terminal(ctx context.Context, id uuid.UUID) (*Terminal, error) {
	s.mu.Lock()
	t := s.terminals[id]
	s.mu.Unlock()
	if t != nil {
		return t, nil
	}
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	return newTerminal(s, *row), nil
}

func (s *Service) forget(t *Terminal) {
	time.AfterFunc(keepEnded, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.terminals, t.row.ID)
	})
}

// ServerDeleted drops the terminals of a deleted server; all of them had ended.
func (s *Service) ServerDeleted(serverID uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, t := range s.terminals {
		if t.row.ServerID == serverID {
			delete(s.terminals, id)
			t.mu.Lock()
			t.gone = true
			t.signal()
			t.mu.Unlock()
		}
	}
}

// Input is a new session.
type Input struct {
	ServerID         uuid.UUID
	Name             string
	Purpose          string
	WorkingDirectory string
	Cols, Rows       int
	// Command runs instead of a login shell, with Env.
	Command []string
	Env     map[string]string
}

// reserve counts the sessions of a server, including those being created.
func (s *Service) reserve(serverID uuid.UUID) (release func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.opening[serverID]
	for _, t := range s.terminals {
		t.mu.Lock()
		if t.row.ServerID == serverID && t.row.Status != StatusEnded {
			n++
		}
		t.mu.Unlock()
	}
	if n >= s.maxPerServer {
		return nil, core.Conflict("too_many_sessions", "Sesi di server ini sudah terlalu banyak")
	}
	s.opening[serverID]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.opening[serverID]--; s.opening[serverID] == 0 {
			delete(s.opening, serverID)
		}
	}, nil
}

// Create opens a terminal: a login shell of the server's user, in tmux when the
// server has it. With a chat in ctx it belongs to that chat, else to the user.
func (s *Service) Create(ctx context.Context, in Input) (*Session, error) {
	serverName, err := s.servers.Name(ctx, in.ServerID)
	if err != nil {
		return nil, err
	}
	release, err := s.reserve(in.ServerID)
	if err != nil {
		return nil, err
	}
	defer release()
	client, err := s.servers.Dial(ctx, in.ServerID)
	if err != nil {
		return nil, err
	}
	failed := func(err error) error {
		_ = client.Close()
		slog.Error("Opening a terminal failed", "server_id", in.ServerID, "error", err)
		return core.NewError(http.StatusBadGateway, "terminal_failed", "Terminal tidak bisa dibuka di server")
	}
	m := machineOf(client.Agent)
	place, err := m.survey(ctx, client, in.WorkingDirectory)
	if err != nil {
		return nil, failed(err)
	}
	if !place.directory {
		_ = client.Close()
		return nil, core.NewError(http.StatusBadRequest, "working_directory_missing", "Folder itu tidak ada atau tidak bisa dibuka")
	}

	actor, now := core.Actor(ctx), time.Now()
	row := Record{ID: core.NewID(), ServerID: in.ServerID, Name: in.Name, Purpose: in.Purpose, WorkingDirectory: in.WorkingDirectory,
		Persistent: place.persistent, Recording: s.recordings.Days() > 0, Status: StatusRunning, Cols: in.Cols, Rows: in.Rows, LoginID: place.login, BootID: place.boot,
		CreatedByID: actor.ID, CreatedByName: actor.Name, CreatedAt: now, LastActivityAt: now, Command: in.Command, Env: in.Env}
	row.hold(ControlUser, actor)
	if via := core.ViaFrom(ctx); via.Connection.ID != uuid.Nil {
		row.ConnectionID = &via.Connection.ID
		if row.release(); via.Chat != nil {
			row.ChatID = &via.Chat.ID
			row.hold(ControlAI, *via.Chat)
		}
	}
	if row.Cols == 0 {
		row.Cols = 80
	}
	if row.Rows == 0 {
		row.Rows = 24
	}
	// Stored first: a terminal that no row knows of would run on unseen.
	if err := s.repo.Create(ctx, &row); err != nil {
		_ = client.Close()
		return nil, err
	}
	if row.ConnectionID != nil { // stored, so its names can be read
		if stored, err := s.repo.Find(ctx, row.ID); err == nil {
			row.Names = stored.Names
		}
	}
	row.ServerName, row.ServerAgent = serverName, client.Agent
	t := newTerminal(s, row)
	command, err := m.start(s.servers.ID().String(), &row)
	if err == nil {
		err = t.start(client, command)
	}
	if err != nil {
		t.end(ctx, "exited")
		return nil, failed(err)
	}
	s.mu.Lock()
	s.terminals[row.ID] = t
	s.mu.Unlock()
	core.Background.Go("Session failed", func() { t.follow(s.ctx, true) })
	s.audit.Record(ctx, audit.Entry{Action: "session.create", Server: t.server(), Session: t.ref(), Details: map[string]any{"purpose": row.Purpose, "working_directory": row.WorkingDirectory}})
	s.publish(&row)
	s.servers.Changed(ctx, row.ServerID)
	return t.Session(), nil
}

// hold gives control to a user or a chat.
func (row *Record) hold(kind string, holder core.Ref) {
	now := time.Now()
	row.ControlID, row.ControlName, row.ControlKind, row.ControlSince, row.ControlLocal = &holder.ID, &holder.Name, &kind, &now, false
}

// release takes control from whoever has it: it goes back to the chat of the session.
func (row *Record) release() {
	row.ControlID, row.ControlName, row.ControlKind, row.ControlSince, row.ControlLocal = nil, nil, nil, nil, false
	if row.ChatID != nil && row.Names.ChatLabel != nil {
		row.hold(ControlAI, core.Ref{ID: *row.ChatID, Name: *row.Names.ChatLabel})
	}
}

// Take gives control to the logged-in user, also when someone else holds it.
func (s *Service) Take(ctx context.Context, id uuid.UUID, note string) (*Session, error) {
	return s.control(ctx, id, "session.control_take", note, func(row *Record, user core.Ref) { row.hold(ControlUser, user) })
}

// OnHandover sets what is told of a session that now belongs to another chat.
func (s *Service) OnHandover(f func(ctx context.Context, id, connectionID, chatID uuid.UUID)) {
	s.handed = f
}

// Handover gives the session and control of it to a chat. The caller has checked that it
// may have both.
func (s *Service) Handover(ctx context.Context, id uuid.UUID, chatID uuid.UUID) error {
	return s.hand(ctx, id, chatID, false)
}

// Inherit gives the session to a chat that goes on in place of the one before. A user who
// holds control keeps it, and gives it to the new chat.
func (s *Service) Inherit(ctx context.Context, id uuid.UUID, chatID uuid.UUID) error {
	return s.hand(ctx, id, chatID, true)
}

func (s *Service) hand(ctx context.Context, id uuid.UUID, chatID uuid.UUID, keepUser bool) error {
	t, err := s.Terminal(ctx, id)
	if err != nil {
		return err
	}
	from := ""
	err = t.update(ctx, func(row *Record) error {
		if row.Status == StatusEnded {
			return errEnded
		}
		if row.ControlName != nil {
			from = *row.ControlName
		}
		row.ChatID = &chatID
		return nil
	})
	if err != nil {
		return err
	}
	// Stored, so the names of the chat can be read.
	stored, err := s.repo.Find(ctx, id)
	if err != nil {
		return err
	}
	if err := t.update(ctx, func(row *Record) error {
		row.Names = stored.Names
		if !keepUser || !row.ControlLocal && (row.ControlKind == nil || *row.ControlKind == ControlAI) {
			row.release()
		}
		return nil
	}); err != nil {
		return err
	}
	details := map[string]any{"to": core.RefOf(stored.ChatID, stored.Names.ChatLabel)}
	if from != "" {
		details["from"] = from
	}
	s.audit.Record(ctx, audit.Entry{Action: "session.handover", Server: t.server(), Session: t.ref(), Details: details})
	if s.handed != nil && stored.Names.ChatConnectionID != nil {
		s.handed(ctx, id, *stored.Names.ChatConnectionID, chatID)
	}
	return nil
}

// Release gives up control; the logged-in user must hold it.
func (s *Service) Release(ctx context.Context, id uuid.UUID, note string) (*Session, error) {
	return s.control(ctx, id, "session.control_release", note, nil)
}

func (s *Service) control(ctx context.Context, id uuid.UUID, action, note string, take func(*Record, core.Ref)) (*Session, error) {
	t, err := s.Terminal(ctx, id)
	if err != nil {
		return nil, err
	}
	user := core.Actor(ctx)
	details := map[string]any{}
	if note != "" {
		details["note"] = note
	}
	err = t.update(ctx, func(row *Record) error {
		if row.Status == StatusEnded {
			return errEnded
		}
		if row.ControlName != nil {
			details["from"] = *row.ControlName
		}
		if take != nil {
			take(row, user)
			return nil
		}
		if row.ControlID == nil || *row.ControlID != user.ID {
			return errNotInControl
		}
		row.release()
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.audit.Record(ctx, audit.Entry{Action: action, Server: t.server(), Session: t.ref(), Details: details})
	s.controlled(ctx, t)
	return t.Session(), nil
}

// controlled tells a PC who holds control now. One that cannot be told says itself, when
// it is connected again, whether somebody there still holds it.
func (s *Service) controlled(ctx context.Context, t *Terminal) {
	if !t.row.ServerAgent {
		return
	}
	conn, err := s.servers.Dial(ctx, t.row.ServerID)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	t.mu.Lock()
	row := t.row
	t.mu.Unlock()
	if err := controlled(ctx, conn, &row); err != nil {
		slog.Warn("Telling a PC who holds control failed", "session_id", row.ID, "error", err)
	}
}

// LocalControl is for people at a PC who take, release, or resize a terminal there.
func (s *Service) LocalControl(serverID uuid.UUID, c server.LocalControl) {
	s.mu.Lock()
	t := s.terminals[c.ID]
	s.mu.Unlock()
	if t != nil && t.row.ServerID == serverID {
		t.local(s.ctx, c)
	}
}

// ReleaseAll takes control away from a user who may no longer control sessions.
func (s *Service) ReleaseAll(ctx context.Context, user core.Ref) {
	s.mu.Lock()
	var held []*Terminal
	for _, t := range s.terminals {
		t.mu.Lock()
		if t.row.ControlID != nil && *t.row.ControlID == user.ID {
			held = append(held, t)
		}
		t.mu.Unlock()
	}
	s.mu.Unlock()
	for _, t := range held {
		if _, err := s.Release(core.WithActor(ctx, user), t.row.ID, "Izin user dicabut"); err != nil {
			slog.Warn("Releasing a session failed", "session_id", t.row.ID, "error", err)
		}
	}
}

var errEnded = core.Conflict("session_ended", "Sesi ini sudah berakhir")

// Interrupt sends Ctrl+C, whoever holds control.
func (s *Service) Interrupt(ctx context.Context, id uuid.UUID) (*Session, error) {
	t, err := s.Terminal(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := t.send([]byte{3}, func() error { return nil }); err != nil {
		return nil, err
	}
	s.audit.Record(ctx, audit.Entry{Action: "session.interrupt", Server: t.server(), Session: t.ref()})
	return t.Session(), nil
}

// Terminate ends the terminal and waits until that is certain.
func (s *Service) Terminate(ctx context.Context, id uuid.UUID) (*Session, error) {
	t, err := s.Terminal(ctx, id)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	status, persistent, shell := t.row.Status, t.row.Persistent, t.shell
	t.mu.Unlock()
	if status == StatusEnded {
		return nil, errEnded
	}
	if persistent {
		client, err := s.servers.Dial(ctx, t.row.ServerID)
		if err != nil {
			return nil, err
		}
		defer func() { _ = client.Close() }()
		t.setTerminated(true)
		if err := machineOf(client.Agent).kill(ctx, client, id.String()); err != nil {
			t.setTerminated(false)
			return nil, core.NewError(http.StatusBadGateway, "terminal_failed", "Terminal tidak bisa diakhiri")
		}
	} else {
		t.setTerminated(true)
		if shell != nil {
			_ = shell.Close() // sshd hangs up the terminal
		}
	}
	s.audit.Record(ctx, audit.Entry{Action: "session.terminate", Server: t.server(), Session: t.ref()})
	// follow notices the end and stores it.
	for {
		t.mu.Lock()
		changed, ended := t.changed, t.row.Status == StatusEnded
		t.mu.Unlock()
		if ended {
			return t.Session(), nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (t *Terminal) setTerminated(v bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.terminated = v
}

// Opener returns who opened a session of a server, or core.ErrNotFound when it has ended.
func (s *Service) Opener(ctx context.Context, serverID uuid.UUID, sessionID string) (core.Ref, error) {
	id, err := uuid.Parse(sessionID)
	if err != nil {
		return core.Ref{}, core.ErrNotFound
	}
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return core.Ref{}, err
	}
	if row.ServerID != serverID || row.Status == StatusEnded {
		return core.Ref{}, core.ErrNotFound
	}
	return core.Ref{ID: row.CreatedByID, Name: row.CreatedByName}, nil
}

// Origin answers where a sudo request came from: the session it names, if that is a
// session of this server, and whether the SSH login number agrees ("match",
// "mismatch", or "unknown"). A session that ended is always "unknown", because login
// numbers start over at a reboot. It is a hint: every session is the same user there.
func (s *Service) Origin(ctx context.Context, serverID uuid.UUID, sessionID, loginID string) approval.Origin {
	nowhere := approval.Origin{Check: "unknown"}
	id, err := uuid.Parse(sessionID)
	if err != nil {
		return nowhere
	}
	row, err := s.repo.Find(ctx, id)
	if err != nil || row.ServerID != serverID {
		return nowhere
	}
	check := "unknown"
	if row.Status != StatusEnded && row.LoginID != nil && loginID != "" {
		check = "mismatch"
		if *row.LoginID == loginID {
			check = "match"
		}
	}
	origin := approval.Origin{Session: &core.Ref{ID: row.ID, Name: row.Name}, Check: check}
	if controller := row.Controller(); controller != nil {
		origin.Via = core.Via{Connection: *controller, Chat: core.RefOf(row.ChatID, row.Names.ChatLabel)}
	}
	return origin
}
