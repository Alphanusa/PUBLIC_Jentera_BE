package server

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"log/slog"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/permission"
)

const enrollmentTTL = 15 * time.Minute

// Repository is the storage this service uses; *Repository satisfies it.
type Repository interface {
	// Installation returns the id of this Jentera, which never changes.
	Installation(ctx context.Context) (uuid.UUID, error)
	Create(ctx context.Context, server *Record) error
	List(ctx context.Context) ([]Record, error)
	Find(ctx context.Context, id uuid.UUID) (*Record, error)
	Update(ctx context.Context, server *Record, columns ...string) error
	Delete(ctx context.Context, id uuid.UUID) (bool, error)
	ReplaceEnrollment(ctx context.Context, enrollment *Enrollment) error
	UseEnrollment(ctx context.Context, tokenHash []byte) (uuid.UUID, error)
}

// Service keeps the inventory and one SSH connection to every server. The
// connections live in this process, so only one Jentera may run on a database.
type Service struct {
	repo      Repository
	vault     *core.Vault
	audit     *audit.Service
	events    *core.Events
	agent     *AgentFiles
	name      string // what servers call this Jentera
	publicURL string
	sudo      SudoHandler
	git       GitHandler
	install   InstallFunc // nil: servers fetch their script from publicURL
	deleted   func(id uuid.UUID)

	onConnected    func(ctx context.Context, id uuid.UUID)
	onAgentChanged func(ctx context.Context, id uuid.UUID)

	localControl func(serverID uuid.UUID, c LocalControl)

	mu    sync.Mutex
	ctx   context.Context // nil until Start
	id    uuid.UUID       // this Jentera, known from Start
	links map[uuid.UUID]*link
}

// New makes the service. Servers that several Jenteras share show name to their owner.
func New(repo Repository, vault *core.Vault, audit *audit.Service, events *core.Events, agent *AgentFiles, name, publicURL string) *Service {
	return &Service{repo: repo, vault: vault, audit: audit, events: events, agent: agent, name: name, publicURL: publicURL, links: map[uuid.UUID]*link{}}
}

// HostKey is a server's public key as people compare it.
type HostKey struct {
	Algorithm   string `json:"algorithm"`
	Fingerprint string `json:"fingerprint"`
}

type enrollmentView struct {
	ExpiresAt time.Time  `json:"expires_at"`
	UsedAt    *time.Time `json:"used_at"`
}

// Server is a server as the API shows it.
type Server struct {
	ID                 uuid.UUID       `json:"id"`
	Name               string          `json:"name"`
	Platform           string          `json:"platform"`
	Agent              bool            `json:"agent"`
	Host               string          `json:"host"`
	Port               int             `json:"port"`
	Username           string          `json:"username"`
	Environment        string          `json:"environment"`
	Tags               []string        `json:"tags"`
	Description        string          `json:"description"`
	ProjectFolder      string          `json:"project_folder"`
	HeavyLimit         int             `json:"heavy_limit"`
	Enabled            bool            `json:"enabled"`
	Status             string          `json:"status"`
	StatusReason       *string         `json:"status_reason"`
	HostKey            *HostKey        `json:"host_key"`
	Enrollment         *enrollmentView `json:"enrollment"`
	AgentVersion       *string         `json:"agent_version"`
	LatestAgentVersion *string         `json:"latest_agent_version"`
	Sudo               string          `json:"sudo"`
	SudoHeldReason     *string         `json:"sudo_held_reason"`
	Readiness          json.RawMessage `json:"readiness"`
	ActiveSessions     int             `json:"active_sessions"`
	LastConnectedAt    *time.Time      `json:"last_connected_at"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
}

// Where an install command runs.
const (
	RunOnServer   = "server"
	RunOnComputer = "computer" // the user's own, from which it reaches the server
)

// EnrollmentCommand is the install command. Only this answer ever holds the link.
type EnrollmentCommand struct {
	Command   string    `json:"command"`
	RunOn     string    `json:"run_on"`
	ExpiresAt time.Time `json:"expires_at"`
}

// InstallFunc returns a command for the user's own computer that runs script on server as
// root. The script downloads one of programs, by the name at the end of its address.
type InstallFunc func(server *Record, script string, programs map[string][]byte) (command string, err error)

func (s *Service) view(row *Record) *Server {
	v := &Server{ID: row.ID, Name: row.Name, Platform: row.Platform, Agent: row.Agent, Host: row.Host, Port: row.Port, Username: row.Username, Environment: row.Environment,
		Tags: row.Tags, Description: row.Description, ProjectFolder: projectFolder(row), HeavyLimit: row.HeavyLimit, Enabled: row.Enabled, AgentVersion: row.AgentVersion, LatestAgentVersion: &s.agent.Version,
		Sudo: row.Sudo, SudoHeldReason: row.SudoHeldReason, Readiness: row.Readiness, ActiveSessions: row.ActiveSessions,
		LastConnectedAt: row.LastConnectedAt, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	if key := parseHostKey(row.HostKey); key != nil {
		v.HostKey = &HostKey{key.Type(), ssh.FingerprintSHA256(key)}
	}
	if row.Agent {
		v.LatestAgentVersion = nil // the desktop app keeps itself up to date
	}
	if e := row.Enrollment; e != nil {
		v.Enrollment = &enrollmentView{e.ExpiresAt, e.UsedAt}
	}
	switch {
	case !row.Enabled:
		v.Status = StatusDisabled
	case row.HostKey == nil:
		v.Status = StatusPending
	default:
		status, reason := s.status(row.ID)
		v.Status = status
		if reason != "" {
			v.StatusReason = &reason
		}
		if row.Agent && row.LastConnectedAt == nil && status != StatusConnected {
			v.Status, v.StatusReason = StatusPending, nil
		}
	}
	return v
}

// publish sends the server as it is now to the browsers.
func (s *Service) publish(ctx context.Context, id uuid.UUID) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		if !errors.Is(err, core.ErrNotFound) && ctx.Err() == nil {
			slog.Error("Reading a server for its event failed", "server_id", id, "error", err)
		}
		return
	}
	s.events.Publish(core.Event{Type: "server.updated", Data: s.view(row), Permission: permission.ServerRead})
}

// Changed is for modules whose changes show on the server, such as a new terminal.
func (s *Service) Changed(ctx context.Context, id uuid.UUID) { s.publish(ctx, id) }

func (s *Service) List(ctx context.Context) ([]*Server, error) {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]*Server, len(rows))
	for i := range rows {
		views[i] = s.view(&rows[i])
	}
	return views, nil
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Server, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.view(row), nil
}

// Input is a new server. Empty fields get the defaults of the API.
type Input struct {
	Name, Host  string
	Port        int
	Username    string
	Tags        []string
	Description string
	Platform    string
	PublicKey   string // of a computer whose agent connects by itself
}

// Created is a new server with what comes next: Agent for a computer that connects by
// itself, or else Enrollment.
type Created struct {
	Server     *Server            `json:"server"`
	Enrollment *EnrollmentCommand `json:"enrollment"`
	Agent      *AgentAccess       `json:"agent"`
}

// Create registers a server with keys of its own.
func (s *Service) Create(ctx context.Context, in Input) (*Created, error) {
	now := time.Now()
	row := &Record{ID: core.NewID(), Name: in.Name, Host: in.Host, Port: in.Port, Username: in.Username, Environment: "development", Platform: cmp.Or(in.Platform, PlatformLinux),
		Tags: append([]string{}, in.Tags...), Description: in.Description, Enabled: true, Sudo: "off", CreatedAt: now, UpdatedAt: now}
	details := map[string]any{"host": in.Host}
	if in.PublicKey != "" || in.Platform == PlatformWindows {
		if s.install != nil { // like a server, the PC could not reach this Jentera
			return nil, errUnsupported
		}
		key, err := agentKey(in.PublicKey)
		if err != nil {
			return nil, err
		}
		row.Agent, row.HostKey, details = true, &key, map[string]any{"platform": row.Platform, "fingerprint": fingerprint(key)}
		row.Host, row.Port, row.Username = "", 0, ""
	} else {
		if row.Port == 0 {
			row.Port = 22
		}
		if row.Username == "" {
			row.Username = "jentera"
		}
		details["port"], details["username"] = row.Port, row.Username
	}
	if by := core.Actor(ctx); by.ID != uuid.Nil {
		row.CreatedByID, row.CreatedByName = &by.ID, &by.Name
	}
	if err := s.newKeys(row); err != nil {
		return nil, err
	}
	if err := s.repo.Create(ctx, row); err != nil {
		return nil, nameTaken(err)
	}
	s.audit.Record(ctx, audit.Entry{Action: "server.create", Server: ref(row), Details: details})
	created := &Created{}
	var err error
	if row.Agent {
		created.Agent, err = s.agentAccess(row)
		s.publish(ctx, row.ID)
	} else {
		created.Enrollment, err = s.enroll(ctx, row)
	}
	if err != nil {
		return nil, err
	}
	created.Server, err = s.Get(ctx, row.ID)
	return created, err
}

func nameTaken(err error) error {
	if errors.Is(err, core.ErrDuplicate) {
		return core.Conflict("name_taken", "Nama server sudah dipakai")
	}
	return err
}

func ref(row *Record) core.Ref { return core.Ref{ID: row.ID, Name: row.Name} }

// Enroll replaces the server's install link.
func (s *Service) Enroll(ctx context.Context, id uuid.UUID) (*EnrollmentCommand, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	if row.Agent {
		return nil, errUnsupported
	}
	return s.enroll(ctx, row)
}

// InstallWith replaces the install links by the commands of f, for a Jentera that its
// servers cannot reach. Call it before serving requests.
func (s *Service) InstallWith(f InstallFunc) { s.install = f }

func (s *Service) enroll(ctx context.Context, row *Record) (*EnrollmentCommand, error) {
	token, now := core.RandomToken(), time.Now()
	e := &Enrollment{ID: core.NewID(), ServerID: row.ID, TokenHash: core.HashToken(token), CreatedAt: now, ExpiresAt: now.Add(enrollmentTTL)}
	if err := s.repo.ReplaceEnrollment(ctx, e); err != nil {
		return nil, err
	}
	command := &EnrollmentCommand{Command: "curl -fsSL " + s.publicURL + "/s/" + token + " | sudo bash", RunOn: RunOnServer, ExpiresAt: e.ExpiresAt}
	if s.install != nil {
		script, err := s.script(row)
		if err != nil {
			return nil, err
		}
		command.RunOn = RunOnComputer
		if command.Command, err = s.install(row, script, s.agent.Programs()); err != nil {
			return nil, err
		}
	}
	s.audit.Record(ctx, audit.Entry{Action: "server.enrollment_create", Server: ref(row)})
	s.publish(ctx, row.ID)
	return command, nil
}

// script returns the install script of one server. It holds no secret.
func (s *Service) script(row *Record) (string, error) {
	login, err := s.signer(row)
	if err != nil {
		return "", err
	}
	permit, err := s.permitKey(row)
	if err != nil {
		return "", err
	}
	return s.agent.Script(s.publicURL, s.ID().String(), s.name, row.Username, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(login.PublicKey())))+" jentera",
		encodePermitKey(permit.Public().(ed25519.PublicKey)), row.ID.String())
}

// InstallScript uses up an install link and returns its script.
func (s *Service) InstallScript(ctx context.Context, token string) (string, error) {
	id, err := s.repo.UseEnrollment(ctx, core.HashToken(token))
	if err != nil {
		return "", err
	}
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return "", err
	}
	script, err := s.script(row)
	if err != nil {
		return "", err
	}
	s.audit.Record(ctx, audit.Entry{Action: "server.enrollment_use", Server: ref(row)})
	s.publish(ctx, id)
	return script, nil
}

// Program returns a file that the install script downloads.
func (s *Service) Program(name string) ([]byte, bool) { return s.agent.Program(name) }

// Change holds the fields to change; nil leaves one as it is.
type Change struct {
	Name, Host  *string
	Port        *int
	Tags        *[]string
	Description *string
	// ProjectFolder is for servers. A computer with an agent has its own setting.
	ProjectFolder *string
	// HeavyLimit is not for Windows yet.
	HeavyLimit *int
	Enabled    *bool
}

func (s *Service) Update(ctx context.Context, id uuid.UUID, change Change) (*Server, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	if row.Agent && (change.Host != nil || change.Port != nil || change.ProjectFolder != nil) {
		return nil, errUnsupported
	}
	if row.Platform == PlatformWindows && change.HeavyLimit != nil {
		return nil, errUnsupported
	}
	var fields []string
	set(&fields, "name", &row.Name, change.Name)
	set(&fields, "description", &row.Description, change.Description)
	if change.Tags != nil && !slices.Equal(row.Tags, *change.Tags) {
		row.Tags, fields = append([]string{}, *change.Tags...), append(fields, "tags")
	}
	if before := row.ProjectFolder; change.ProjectFolder != nil {
		if err := setProjectFolder(row, *change.ProjectFolder); err != nil {
			return nil, err
		}
		if row.ProjectFolder != before {
			fields = append(fields, "project_folder")
			// Now, while the person is there to choose another.
			if s.Connected(id) {
				if err := s.MakeFolder(ctx, id, projectFolder(row)); err != nil {
					return nil, err
				}
			}
		}
	}
	if before := row.HeavyLimit; change.HeavyLimit != nil {
		if set(&fields, "heavy_limit", &row.HeavyLimit, change.HeavyLimit); row.HeavyLimit != before && s.Connected(id) {
			if err := s.applyHeavy(ctx, row); err != nil {
				return nil, err
			}
		}
	}
	plain := len(fields)
	set(&fields, "host", &row.Host, change.Host)
	set(&fields, "port", &row.Port, change.Port)
	set(&fields, "enabled", &row.Enabled, change.Enabled)
	if len(fields) == 0 {
		return s.view(row), nil
	}
	if err := s.repo.Update(ctx, row, fields...); err != nil {
		return nil, nameTaken(err)
	}
	s.audit.Record(ctx, audit.Entry{Action: "server.update", Server: ref(row), Details: map[string]any{"fields": fields}})
	if len(fields) > plain {
		s.restart(row)
	}
	s.publish(ctx, id)
	return s.Get(ctx, id)
}

func set[T comparable](fields *[]string, name string, current, wanted *T) {
	if wanted != nil && *wanted != *current {
		*current, *fields = *wanted, append(*fields, name)
	}
}

// OnDeleted registers f for deleted servers. Call it before serving requests.
func (s *Service) OnDeleted(f func(id uuid.UUID)) { s.deleted = f }

func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return err
	}
	deleted, err := s.repo.Delete(ctx, id)
	if err != nil {
		return err
	}
	if !deleted {
		return core.Conflict("server_has_sessions", "Masih ada sesi yang berjalan di server ini")
	}
	s.stop(id, ErrAgentGone)
	if s.deleted != nil {
		s.deleted(id)
	}
	s.audit.Record(ctx, audit.Entry{Action: "server.delete", Server: ref(row)})
	s.events.Publish(core.Event{Type: "server.deleted", Data: map[string]uuid.UUID{"id": id}, Permission: permission.ServerRead})
	return nil
}

var errUnreachable = core.NewError(http.StatusBadGateway, "unreachable", "Server tidak bisa dihubungi")

// Scan reads the host key the server shows now, without trusting it.
func (s *Service) Scan(ctx context.Context, id uuid.UUID) (key HostKey, trusted bool, err error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return key, false, err
	}
	if row.Agent {
		return key, false, errUnsupported
	}
	var seen ssh.PublicKey
	_, err = dial(ctx, row.Host, row.Port, row.Username, nil, nil, func(k ssh.PublicKey) error {
		seen = k
		return errScanned
	})
	if seen == nil {
		slog.Info("Reading a host key failed", "server_id", id, "error", err)
		return key, false, errUnreachable
	}
	saved := parseHostKey(row.HostKey)
	return HostKey{seen.Type(), ssh.FingerprintSHA256(seen)}, saved != nil && string(saved.Marshal()) == string(seen.Marshal()), nil
}

// Connect trusts the host key with this fingerprint and connects. It returns once the
// login and the readiness check are done.
func (s *Service) Connect(ctx context.Context, id uuid.UUID, fingerprint string) (*Server, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	if row.Agent {
		return nil, errUnsupported
	}
	if !row.Enabled {
		return nil, core.Conflict("server_disabled", "Server ini dinonaktifkan")
	}
	signer, err := s.signer(row)
	if err != nil {
		return nil, err
	}
	var hostKey ssh.PublicKey
	client, err := dial(ctx, row.Host, row.Port, row.Username, signer, nil, func(k ssh.PublicKey) error {
		if ssh.FingerprintSHA256(k) != fingerprint {
			return errHostKey
		}
		hostKey = k
		return nil
	})
	entry := audit.Entry{Action: "server.connect", Server: ref(row), Details: map[string]any{"fingerprint": fingerprint}}
	if err != nil {
		slog.Info("Connecting to a server failed", "server_id", id, "error", err)
		entry.Outcome = audit.Failed
		result := errUnreachable
		switch {
		case errors.Is(err, errHostKey):
			entry.Outcome = audit.Denied
			result = core.Conflict("fingerprint_mismatch", "Server menunjukkan fingerprint lain")
		case errors.Is(err, errRejected):
			result = core.NewError(http.StatusBadGateway, "login_rejected", "Server menolak login. Pastikan script instalasi sudah selesai dijalankan")
		}
		entry.Details["reason"] = result.Code
		s.audit.Record(ctx, entry)
		return nil, result
	}
	_ = client.Close()

	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey)))
	row.HostKey = &line
	if err := s.repo.Update(ctx, row, "host_key"); err != nil {
		return nil, err
	}
	s.audit.Record(ctx, entry)
	if l := s.restart(row); l != nil {
		select {
		case <-l.settled:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	view, err := s.Get(ctx, id)
	if err == nil && view.Status != StatusConnected {
		return nil, errUnreachable
	}
	return view, err
}

// Check runs the readiness check again.
func (s *Service) Check(ctx context.Context, id uuid.UUID) (*Server, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	l := s.connected(id)
	if l == nil {
		return nil, errNotConnected
	}
	if err := s.inspect(ctx, l, row); err != nil {
		slog.Warn("Readiness check failed", "server_id", id, "error", err)
		return nil, errNotConnected
	}
	s.nowConnected(l.ctx, id)
	return s.Get(ctx, id)
}

const (
	loginLabel  = "login-key "
	permitLabel = "permit-key "
)

func (s *Service) signer(row *Record) (ssh.Signer, error) {
	seed, err := s.vault.Open(loginLabel+row.ID.String(), row.LoginKey)
	if err != nil {
		return nil, err
	}
	return ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
}

func (s *Service) permitKey(row *Record) (ed25519.PrivateKey, error) {
	seed, err := s.vault.Open(permitLabel+row.ID.String(), row.PermitKey)
	if err != nil {
		return nil, err
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// Permit returns the key that signs sudo permits for the server and why permits are
// held back ("": they are not).
func (s *Service) Permit(ctx context.Context, id uuid.UUID) (ed25519.PrivateKey, string, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, "", err
	}
	key, err := s.permitKey(row)
	held := ""
	if row.Sudo == "held" && row.SudoHeldReason != nil {
		held = *row.SudoHeldReason
	}
	return key, held, err
}

func parseHostKey(line *string) ssh.PublicKey {
	if line == nil {
		return nil
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(*line))
	if err != nil {
		return nil
	}
	return key
}

// ID returns the id of this Jentera. Servers may be shared with others.
func (s *Service) ID() uuid.UUID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.id
}

// Owner returns who added the server, or nil when that is not known.
func (s *Service) Owner(ctx context.Context, id uuid.UUID) (*core.Ref, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	return core.RefOf(row.CreatedByID, row.CreatedByName), nil
}

// Name returns the server's name.
func (s *Service) Name(ctx context.Context, id uuid.UUID) (string, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return "", err
	}
	return row.Name, nil
}
