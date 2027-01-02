package server

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net"
	"time"

	"log/slog"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
)

const (
	StatusPending        = "pending"
	StatusConnected      = "connected"
	StatusDisconnected   = "disconnected"
	StatusHostKeyChanged = "host_key_changed"
	StatusDisabled       = "disabled"

	checkTimeout  = 15 * time.Second
	maxRetryDelay = time.Minute
	// A server that refuses the login is not asked often: tools such as fail2ban
	// would block Jentera's address.
	rejectedDelay = 5 * time.Minute
	// maxSudoConns is how many jentera-sudo calls of one server are served at once.
	maxSudoConns = 100
)

var errNotConnected = core.Conflict("server_not_connected", "Server sedang tidak terhubung")

// SudoHandler serves one jentera-sudo call. clock is the server's clock minus ours,
// and linkDown is closed when the SSH connection ends.
type SudoHandler func(ctx context.Context, server core.Ref, username string, clock time.Duration, conn net.Conn, linkDown <-chan struct{})

// OnSudo registers the handler of sudo requests. Call it before Start.
func (s *Service) OnSudo(h SudoHandler) { s.sudo = h }

// OnConnected registers what runs, in the background, each time a server has connected.
// Call it before Start.
func (s *Service) OnConnected(f func(ctx context.Context, id uuid.UUID)) { s.onConnected = f }

func (s *Service) nowConnected(ctx context.Context, id uuid.UUID) {
	s.publish(ctx, id)
	if s.onConnected != nil {
		core.Background.Go("Looking at a connected server failed", func() { s.onConnected(ctx, id) })
	}
}

// link keeps one server connected. Its fields are guarded by Service.mu.
type link struct {
	ctx     context.Context // ends when the server is disabled, deleted, or changed
	cancel  context.CancelCauseFunc
	settled chan struct{} // closed after the first attempt
	status  string
	reason  string
	client  *ssh.Client
	down    chan struct{} // closed when client ends
	clock   time.Duration
	socket  bool // the sudo socket is open
	git     bool // the socket for git is open
}

// Start connects to every server that a user has confirmed, until ctx ends.
func (s *Service) Start(ctx context.Context) error {
	id, err := s.repo.Installation(ctx)
	if err != nil {
		return err
	}
	rows, err := s.repo.List(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.ctx, s.id = ctx, id
	s.mu.Unlock()
	for i := range rows {
		s.restart(&rows[i])
	}
	return nil
}

func (s *Service) status(id uuid.UUID) (status, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.links[id]; l != nil {
		return l.status, l.reason
	}
	return StatusDisconnected, ""
}

func (s *Service) connected(id uuid.UUID) *link {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.links[id]; l != nil && l.status == StatusConnected {
		return l
	}
	return nil
}

// stop ends the link of a server. An agent is told why.
func (s *Service) stop(id uuid.UUID, why error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.links[id]; l != nil {
		l.cancel(why)
		delete(s.links, id)
	}
}

// restart drops the server's connection and, if the server should have one, starts
// over. It returns nil when it should not.
func (s *Service) restart(row *Record) *link {
	why := error(nil)
	if !row.Enabled {
		why = ErrAgentDisabled
	}
	s.stop(row.ID, why)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil || !row.Enabled || row.HostKey == nil || row.Agent { // it connects by itself
		return nil
	}
	ctx, cancel := context.WithCancelCause(s.ctx)
	l := &link{ctx: ctx, cancel: cancel, settled: make(chan struct{}), status: StatusDisconnected}
	s.links[row.ID] = l
	core.Background.Go("Server connection failed", func() { s.run(ctx, l, row.ID) })
	return l
}

// set changes the link and reports whether it is still the server's current one.
func (s *Service) set(l *link, id uuid.UUID, change func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
	return s.links[id] == l
}

func (s *Service) run(ctx context.Context, l *link, id uuid.UUID) {
	delay := time.Second
	settled := false
	settle := func() {
		if !settled {
			settled = true
			close(l.settled)
		}
	}
	defer settle()
	for ctx.Err() == nil {
		client, row, err := s.connect(ctx, l, id)
		if errors.Is(err, core.ErrNotFound) || ctx.Err() != nil {
			if client != nil {
				_ = client.Close()
			}
			return
		}
		if err == nil {
			delay = time.Second
			s.nowConnected(ctx, id)
			settle()
			stop := context.AfterFunc(ctx, func() { _ = client.Close() })
			_ = client.Wait()
			stop()
			s.drop(l, id, client, "connection_lost")
			if ctx.Err() != nil {
				return
			}
			slog.Info("Server connection lost", "server_id", id)
			s.publish(ctx, id)
		} else {
			status, reason, wait := StatusDisconnected, "unreachable", delay
			switch {
			case errors.Is(err, errHostKey):
				status, reason = StatusHostKeyChanged, ""
			case errors.Is(err, errRejected):
				reason, wait = "login_rejected", rejectedDelay
			}
			var changed bool
			s.set(l, id, func() {
				changed = l.status != status || l.reason != reason
				l.status, l.reason = status, reason
			})
			if changed {
				slog.Info("Connecting to a server failed", "server_id", id, "error", err)
				s.publish(ctx, id)
			}
			settle()
			if status == StatusHostKeyChanged {
				// Only a person can decide that the new key is right.
				s.audit.Record(ctx, audit.Entry{Action: "server.host_key_changed", Outcome: audit.Denied, Server: ref(row)})
				return
			}
			delay = min(delay*2, maxRetryDelay)
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// connect signs in with the confirmed host key, checks the server, and opens the
// sudo socket.
func (s *Service) connect(ctx context.Context, l *link, id uuid.UUID) (*ssh.Client, *Record, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	client, err := s.dialRow(ctx, row)
	if err != nil {
		return nil, row, err
	}
	s.set(l, id, func() { l.client, l.down = client, make(chan struct{}) })
	if err := s.inspect(ctx, l, row); err != nil {
		s.drop(l, id, client, "unreachable")
		return nil, row, err
	}
	now := time.Now()
	row.LastConnectedAt = &now
	if err := s.repo.Update(ctx, row, "last_connected_at"); err != nil {
		s.drop(l, id, client, "unreachable")
		return nil, row, err
	}
	s.set(l, id, func() { l.status, l.reason = StatusConnected, "" })
	return client, row, nil
}

// drop forgets a connection that ended or that could not be used.
func (s *Service) drop(l *link, id uuid.UUID, client *ssh.Client, reason string) {
	_ = client.Close()
	s.set(l, id, func() {
		l.status, l.reason, l.client, l.socket, l.git = StatusDisconnected, reason, nil, false, false
		close(l.down)
	})
}

func (s *Service) dialRow(ctx context.Context, row *Record) (*ssh.Client, error) {
	signer, err := s.signer(row)
	if err != nil {
		return nil, err
	}
	pinned := parseHostKey(row.HostKey)
	if pinned == nil {
		return nil, errHostKey
	}
	return dial(ctx, row.Host, row.Port, row.Username, signer, pinned, func(k ssh.PublicKey) error {
		if string(k.Marshal()) != string(pinned.Marshal()) {
			return errHostKey
		}
		return nil
	})
}

// inspect runs the readiness check, stores it, and opens the sockets that are not open
// yet.
func (s *Service) inspect(ctx context.Context, l *link, row *Record) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	s.mu.Lock()
	client, down, open := l.client, l.down, l.socket
	s.mu.Unlock()
	if client == nil {
		return errNotConnected
	}
	if row.Agent {
		clock, home, err := inspectPC(ctx, client, row)
		if err != nil {
			return err
		}
		s.openGit(l, client, row, home)
		s.keepHeavy(ctx, client, row)
		s.set(l, row.ID, func() { l.clock = clock })
		return s.repo.Update(ctx, row, "readiness", "agent_version", "host", "username", "project_folder")
	}
	permit, err := s.permitKey(row)
	if err != nil {
		return err
	}
	c, err := check(ctx, client, s.ID().String(), row.ID.String(), encodePermitKey(permit.Public().(ed25519.PublicKey)))
	if err != nil {
		return err
	}
	if !open && c.Home != "" {
		// The folder exists on every server that ran the install script.
		listener, err := client.ListenUnix(c.Home + "/.jentera/" + s.ID().String() + ".sock")
		if err == nil {
			s.set(l, row.ID, func() { l.socket = true })
			go s.serveSudo(ref(row), row.Username, l, listener, down)
		} else {
			slog.Warn("Opening the sudo socket failed", "server_id", row.ID, "error", err)
			if c.sudo == "active" {
				c.sudo, c.heldReason = "held", "Socket izin tidak bisa dibuka"
			}
		}
	}
	s.openGit(l, client, row, c.Home)
	s.keepHeavy(ctx, client, row)
	s.set(l, row.ID, func() { l.clock = c.clock })

	readiness, err := json.Marshal(c.Readiness)
	if err != nil {
		return err
	}
	row.Readiness, row.Sudo, row.SudoHeldReason, row.AgentVersion = readiness, c.sudo, nil, nil
	if c.heldReason != "" {
		row.SudoHeldReason = &c.heldReason
	}
	if c.version != "" {
		row.AgentVersion = &c.version
	}
	return s.repo.Update(ctx, row, "readiness", "sudo", "sudo_held_reason", "agent_version")
}

func (s *Service) serveSudo(server core.Ref, username string, l *link, listener net.Listener, down <-chan struct{}) {
	slots := make(chan struct{}, maxSudoConns)
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
		default:
			_ = conn.Close() // jentera-sudo tries again
			continue
		}
		go func() {
			defer func() { <-slots }()
			defer func() { _ = conn.Close() }()
			s.mu.Lock()
			ctx, clock := s.ctx, l.clock
			s.mu.Unlock()
			if s.sudo != nil {
				s.sudo(ctx, server, username, clock, conn, down)
			}
		}()
	}
}

// Dial opens another SSH connection to a connected server, for a terminal: sshd allows
// only a few channels per connection, and every session needs a login of its own. A PC
// with an agent has one connection, which it opened, and shares it.
func (s *Service) Dial(ctx context.Context, id uuid.UUID) (*Conn, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	l := s.connected(id)
	if l == nil {
		return nil, errNotConnected
	}
	if row.Agent {
		s.mu.Lock()
		defer s.mu.Unlock()
		if l.client == nil {
			return nil, errNotConnected
		}
		return &Conn{l.client, row.Platform, true}, nil
	}
	client, err := s.dialRow(ctx, row)
	if err != nil {
		slog.Warn("Opening a terminal connection failed", "server_id", id, "error", err)
		return nil, errNotConnected
	}
	stop := context.AfterFunc(l.ctx, func() { _ = client.Close() })
	go func() {
		_ = client.Wait()
		stop()
	}()
	return &Conn{client, row.Platform, false}, nil
}

// Connected reports whether a server is connected now.
func (s *Service) Connected(id uuid.UUID) bool { return s.connected(id) != nil }
