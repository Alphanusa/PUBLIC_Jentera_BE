package server

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
)

// Why the connection of an agent ends; docs/agent-windows.md says what it does then.
var (
	ErrAgentGone     = errors.New("the server was deleted")
	ErrAgentDisabled = errors.New("the server is disabled")
	ErrAgentKey      = errors.New("the PC has another key")
	ErrAgentReplaced = errors.New("the PC opened another connection")
)

var errUnsupported = core.Conflict("unsupported", "Tidak berlaku untuk jenis server ini")

// AgentAccess is what an agent needs to know to accept Jentera.
type AgentAccess struct {
	JenteraID   uuid.UUID `json:"jentera_id"`
	JenteraName string    `json:"jentera_name"`
	ServerID    uuid.UUID `json:"server_id"`
	LoginKey    string    `json:"login_key"`
}

func (s *Service) agentAccess(row *Record) (*AgentAccess, error) {
	login, err := s.signer(row)
	if err != nil {
		return nil, err
	}
	return &AgentAccess{s.ID(), s.name, row.ID, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(login.PublicKey())))}, nil
}

// agentKey reads the public key of a PC. The person who registers it is logged in there,
// so nobody has to compare a fingerprint.
func agentKey(text string) (string, error) {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(text))
	if err != nil || key.Type() != ssh.KeyAlgoED25519 {
		return "", core.NewError(http.StatusBadRequest, "validation_error", "Key PC harus Ed25519 dalam format OpenSSH")
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))), nil
}

// ReplaceAgentKey makes key the only one that this PC may use.
func (s *Service) ReplaceAgentKey(ctx context.Context, id uuid.UUID, key string) (*AgentAccess, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	if !row.Agent {
		return nil, errUnsupported
	}
	line, err := agentKey(key)
	if err != nil {
		return nil, err
	}
	row.HostKey = &line
	if err := s.repo.Update(ctx, row, "host_key"); err != nil {
		return nil, err
	}
	s.stop(id, ErrAgentKey)
	s.audit.Record(ctx, audit.Entry{Action: "server.agent_key", Server: ref(row), Details: map[string]any{"fingerprint": fingerprint(line)}})
	s.publish(ctx, id)
	return s.agentAccess(row)
}

func fingerprint(line string) string { return ssh.FingerprintSHA256(parseHostKey(&line)) }

// LocalControl says that a person at the PC took or released a terminal, or changed its
// size while holding it.
type LocalControl struct {
	ID         uuid.UUID
	Local      bool
	Cols, Rows int
}

// OnLocalControl registers f. Call it before Start.
func (s *Service) OnLocalControl(f func(serverID uuid.UUID, c LocalControl)) { s.localControl = f }

// agentAllowed returns why the PC of row may not connect.
func agentAllowed(row *Record, err error) error {
	switch {
	case errors.Is(err, core.ErrNotFound), err == nil && !row.Agent:
		return ErrAgentGone
	case err == nil && !row.Enabled:
		return ErrAgentDisabled
	}
	return err
}

// AgentAllowed returns ErrAgentGone, ErrAgentDisabled, or nil for a PC that wants to
// connect.
func (s *Service) AgentAllowed(ctx context.Context, id uuid.UUID) error {
	return agentAllowed(s.repo.Find(ctx, id))
}

// ServeAgent speaks SSH with the agent of a PC over the connection that it opened, until
// that ends. It returns one of the ErrAgent errors when Jentera ended it.
func (s *Service) ServeAgent(ctx context.Context, id uuid.UUID, conn net.Conn) error {
	row, err := s.repo.Find(ctx, id)
	if err := agentAllowed(row, err); err != nil {
		return err
	}
	signer, err := s.signer(row)
	if err != nil {
		return err
	}
	pinned := parseHostKey(row.HostKey)
	// The PC proves its key here, so nobody else gets as far as replacing its connection.
	client, err := handshake(ctx, conn, row.Name, "jentera", signer, pinned, func(k ssh.PublicKey) error {
		if string(k.Marshal()) != string(pinned.Marshal()) {
			return errHostKey
		}
		return nil
	})
	if errors.Is(err, errHostKey) {
		s.audit.Record(ctx, audit.Entry{Action: "server.host_key_changed", Outcome: audit.Denied, Server: ref(row)})
		return ErrAgentKey
	}
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	linkCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	l := &link{ctx: linkCtx, cancel: cancel, status: StatusDisconnected, client: client, down: make(chan struct{})}
	s.mu.Lock()
	if old := s.links[id]; old != nil {
		old.cancel(ErrAgentReplaced)
	}
	s.links[id] = l
	s.mu.Unlock()
	defer context.AfterFunc(linkCtx, func() { _ = client.Close() })()
	go s.serveLocalControl(id, client.HandleChannelOpen("jentera-control@jentera"))
	go s.serveChanged(linkCtx, l, id, client.HandleChannelOpen("jentera-changed@jentera"))

	err = s.agentConnected(linkCtx, l, id, *row.HostKey)
	if err == nil {
		s.nowConnected(linkCtx, id)
		_ = client.Wait()
	}
	if cause := context.Cause(linkCtx); cause != nil {
		err = cause
	}
	s.drop(l, id, client, "connection_lost")
	s.publish(context.WithoutCancel(ctx), id)
	return err
}

// agentConnected puts the link of a PC that proved key into use.
func (s *Service) agentConnected(ctx context.Context, l *link, id uuid.UUID, key string) error {
	// Read again: whoever changed the server just now did not see this link yet.
	row, err := s.repo.Find(ctx, id)
	if err := agentAllowed(row, err); err != nil {
		return err
	}
	if *row.HostKey != key {
		return ErrAgentKey
	}
	if err := s.inspect(ctx, l, row); err != nil {
		return err
	}
	now := time.Now()
	row.LastConnectedAt = &now
	if err := s.repo.Update(ctx, row, "last_connected_at"); err != nil {
		return err
	}
	s.set(l, id, func() { l.status, l.reason = StatusConnected, "" })
	return nil
}

// accept opens a channel that only brings a message, and closes it.
func accept(channel ssh.NewChannel) {
	if ch, requests, err := channel.Accept(); err == nil {
		go ssh.DiscardRequests(requests)
		_ = ch.Close()
	}
}

// OnAgentChanged registers what runs after an agent said that something on its computer
// changed, and Jentera read again what it says about it. Call it before Start.
func (s *Service) OnAgentChanged(f func(ctx context.Context, serverID uuid.UUID)) {
	s.onAgentChanged = f
}

// serveChanged reads what an agent says about its computer again each time it asks.
func (s *Service) serveChanged(ctx context.Context, l *link, id uuid.UUID, channels <-chan ssh.NewChannel) {
	for channel := range channels {
		accept(channel)
		row, err := s.repo.Find(ctx, id)
		if err == nil {
			err = s.inspect(ctx, l, row)
		}
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("Reading a computer again failed", "server_id", id, "error", err)
			}
			continue
		}
		s.publish(ctx, id)
		if s.onAgentChanged != nil {
			s.onAgentChanged(ctx, id)
		}
	}
}

func (s *Service) serveLocalControl(id uuid.UUID, channels <-chan ssh.NewChannel) {
	for channel := range channels {
		var c LocalControl
		err := json.Unmarshal(channel.ExtraData(), &c)
		accept(channel)
		if err == nil && s.localControl != nil {
			s.localControl(id, c)
		}
	}
}

// inspectPC reads what an agent says about its PC into row.
func inspectPC(ctx context.Context, client *ssh.Client, row *Record) (clock time.Duration, home string, err error) {
	start := time.Now()
	out, err := Agent(ctx, client, "jentera-info", nil)
	if err != nil {
		return 0, "", err
	}
	var info struct {
		AgentVersion  string `json:"agent_version"`
		Hostname      string
		Username      string
		Home          string
		ProjectFolder string `json:"project_folder"`
		Clock         int64
		Tools         map[string]*string
	}
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		return 0, "", err
	}
	readiness := Readiness{CheckedAt: start, Home: clip(info.Home, 4096), Files: []FileCheck{}, Tools: []Tool{}}
	for _, name := range []string{"codex", "claude", "git"} {
		readiness.Tools = append(readiness.Tools, Tool{name, info.Tools[name]})
	}
	if row.Readiness, err = json.Marshal(readiness); err != nil {
		return 0, "", err
	}
	row.Host, row.Username, row.AgentVersion = clip(info.Hostname, 253), clip(info.Username, 256), &info.AgentVersion
	row.ProjectFolder = clip(info.ProjectFolder, 4096)
	return time.Unix(info.Clock, 0).Sub(start).Round(time.Second), info.Home, nil
}

// clip cuts text from a PC to what its column takes.
func clip(text string, most int) string {
	runes := []rune(strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), ""))
	return string(runes[:min(len(runes), most)])
}

// newKeys gives a new server its own login and permit keys.
func (s *Service) newKeys(row *Record) error {
	for label, column := range map[string]*[]byte{loginLabel: &row.LoginKey, permitLabel: &row.PermitKey} {
		seed := make([]byte, 32)
		if _, err := rand.Read(seed); err != nil {
			return err
		}
		*column = s.vault.Seal(label+row.ID.String(), seed)
	}
	return nil
}
