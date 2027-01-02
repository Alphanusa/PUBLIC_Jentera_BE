// Package action keeps the log of what AI does through Jentera, and runs the commands
// that need no terminal.
package action

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/server"
)

const (
	// maxContent is how much of a command or prompt the log keeps, in characters.
	maxContent = 4000
	// maxOutput is how much of each output stream of a command stays in memory.
	maxOutput = 256 << 10
	// keepFinished is how long the output of a finished command stays in memory.
	keepFinished = time.Hour
	// maxRunning is per connection, so a loop of an AI cannot fill the servers.
	maxRunning = 20

	DefaultTimeout = 2 * time.Minute
	MaxTimeout     = time.Hour
)

// Servers runs commands; server.Service satisfies it.
type Servers interface {
	ID() uuid.UUID
	Name(ctx context.Context, id uuid.UUID) (string, error)
	Exec(ctx context.Context, id uuid.UUID, in server.ExecInput, stdout, stderr io.Writer) (int, error)
	// Turn waits until one more heavy command may run.
	Turn(ctx context.Context, id uuid.UUID) (release func(), err error)
}

// Service logs the steps and holds the running commands.
type Service struct {
	repo    Repository
	servers Servers
	audit   *audit.Service

	mu   sync.Mutex
	jobs map[uuid.UUID]*Job
}

func New(repo Repository, servers Servers, audit *audit.Service) *Service {
	return &Service{repo: repo, servers: servers, audit: audit, jobs: map[uuid.UUID]*Job{}}
}

// Start marks what the previous run left behind. Call it once, before serving.
func (s *Service) Start(ctx context.Context) error { return s.repo.Abandon(ctx, time.Now()) }

// Action is a step as the API shows it.
type Action struct {
	ID         uuid.UUID  `json:"id"`
	Connection core.Ref   `json:"connection"`
	Chat       *core.Ref  `json:"chat"`
	Server     *core.Ref  `json:"server"`
	Session    *core.Ref  `json:"session"`
	Kind       string     `json:"kind"`
	Content    string     `json:"content"`
	Purpose    string     `json:"purpose"`
	Status     string     `json:"status"`
	ExitCode   *int       `json:"exit_code"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

// View returns a stored step as the API shows it.
func View(r *Record) *Action {
	return &Action{ID: r.ID, Connection: core.Ref{ID: r.ConnectionID, Name: r.ConnectionLabel}, Chat: core.RefOf(r.ChatID, r.ChatLabel),
		Server: core.RefOf(r.ServerID, r.ServerName), Session: core.RefOf(r.SessionID, r.SessionName), Kind: r.Kind, Content: r.Content, Purpose: r.Purpose,
		Status: r.Status, ExitCode: r.ExitCode, CreatedAt: r.CreatedAt, FinishedAt: r.FinishedAt}
}

// Entry is a step to log.
type Entry struct {
	Kind    string
	Server  *core.Ref
	Session *core.Ref
	Content string
	Purpose string
}

func row(ctx context.Context, e Entry) *Record {
	via := core.ViaFrom(ctx)
	r := &Record{ID: core.NewID(), ConnectionID: via.Connection.ID, Kind: e.Kind, Content: Cut(e.Content, maxContent), Purpose: e.Purpose, Status: StatusRunning, CreatedAt: time.Now()}
	if via.Chat != nil {
		r.ChatID = &via.Chat.ID
	}
	if e.Server != nil {
		r.ServerID, r.ServerName = &e.Server.ID, &e.Server.Name
	}
	if e.Session != nil {
		r.SessionID, r.SessionName = &e.Session.ID, &e.Session.Name
	}
	return r
}

// Cut shortens text to max characters, and drops what PostgreSQL cannot store.
func Cut(text string, max int) string {
	text = strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), "\uFFFD")
	if utf8.RuneCountInString(text) <= max {
		return text
	}
	return string([]rune(text)[:max-1]) + "…"
}

// Log stores a step that is over: it failed when err is not nil. What already happened is
// not undone when the log cannot be written.
func (s *Service) Log(ctx context.Context, e Entry, err error) {
	r := row(ctx, e)
	r.Status, r.FinishedAt = StatusSuccess, &r.CreatedAt
	if err != nil {
		r.Status = StatusFailed
	}
	if err := s.repo.Create(context.WithoutCancel(ctx), r); err != nil {
		slog.Error("Logging a step of an AI failed", "kind", e.Kind, "error", err)
	}
}

// Command is a command that needs no terminal.
type Command struct {
	ServerID uuid.UUID
	Script   string // for sh, or PowerShell on a PC
	Cwd      string
	Env      map[string]string
	Stdin    string
	Timeout  time.Duration // from its beginning; zero means DefaultTimeout
	Heavy    bool          // it waits for its turn among those of the server
	Purpose  string
	Kind     string // KindCommand when empty
}

// Job is a command that runs or ran a short time ago.
type Job struct {
	ID     uuid.UUID
	Server core.Ref
	Origin core.Via
	Begun  <-chan struct{} // closed when it runs, after its turn came
	Done   <-chan struct{} // closed at the end

	stdout, stderr tail
	cancel         context.CancelCauseFunc

	mu  sync.Mutex
	row *Record
}

var (
	errTimeout     = errors.New("timed out")
	errInterrupted = errors.New("interrupted")
)

// Run starts a command in the name of the AI in ctx. The command goes on when ctx ends.
func (s *Service) Run(ctx context.Context, c Command) (*Job, error) {
	name, err := s.servers.Name(ctx, c.ServerID)
	if err != nil {
		return nil, err
	}
	if c.Timeout == 0 {
		c.Timeout = DefaultTimeout
	}
	if c.Kind == "" {
		c.Kind = KindCommand
	}
	ref := core.Ref{ID: c.ServerID, Name: name}
	r := row(ctx, Entry{Kind: c.Kind, Server: &ref, Content: c.Script, Purpose: c.Purpose})
	begun, done := make(chan struct{}), make(chan struct{})
	running, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	job := &Job{ID: r.ID, Server: ref, Origin: core.ViaFrom(ctx), Begun: begun, Done: done, cancel: cancel, row: r}

	s.mu.Lock()
	n := 0
	for _, other := range s.jobs {
		if other.Origin.Connection.ID == job.Origin.Connection.ID && other.Status() == StatusRunning {
			n++
		}
	}
	if n >= maxRunning {
		s.mu.Unlock()
		cancel(nil)
		return nil, core.Conflict("too_many_commands", "Terlalu banyak command yang masih berjalan. Tunggu atau hentikan dulu yang lama")
	}
	s.jobs[job.ID] = job
	s.mu.Unlock()
	if err := s.repo.Create(ctx, r); err != nil {
		cancel(nil)
		s.forget(job.ID)
		return nil, err
	}
	// jentera-sudo names the command with these, so a person sees who asks, and git asks
	// with them for what the connection may use.
	env := map[string]string{"JENTERA_ID": s.servers.ID().String(), "JENTERA_SESSION": job.ID.String()}
	git, value := server.GitEnv()
	env[git] = value
	maps.Copy(env, c.Env)
	core.Background.Go("Command failed", func() {
		defer close(done)
		defer cancel(nil)
		if c.Heavy {
			release, err := s.servers.Turn(running, c.ServerID)
			if err != nil {
				s.finish(running, job, 0, err)
				return
			}
			defer release()
			env["JENTERA_HEAVY"] = "1" // what it starts itself has its turn with it
		}
		close(begun)
		timer := time.AfterFunc(c.Timeout, func() { cancel(errTimeout) })
		defer timer.Stop()
		code, err := s.servers.Exec(running, c.ServerID, server.ExecInput{Script: c.Script, Cwd: c.Cwd, Env: env, Stdin: strings.NewReader(c.Stdin)}, &job.stdout, &job.stderr)
		s.finish(running, job, code, err)
	})
	return job, nil
}

func (s *Service) finish(ctx context.Context, job *Job, code int, err error) {
	now := time.Now()
	job.mu.Lock()
	r := job.row
	r.FinishedAt = &now
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errTimeout):
		r.Status = StatusTimedOut
	case errors.Is(cause, errInterrupted):
		r.Status = StatusInterrupted
	case err != nil:
		r.Status = StatusUnknown
		var known *core.APIError
		if errors.As(err, &known) { // it did not start
			r.Status = StatusFailed
			_, _ = job.stderr.Write([]byte(known.Message))
		}
	default:
		r.Status, r.ExitCode = StatusSuccess, &code
		if code != 0 {
			r.Status = StatusFailed
		}
	}
	stored := *r
	job.mu.Unlock()
	ctx = context.WithoutCancel(ctx)
	if err := s.repo.Finish(ctx, &stored); err != nil {
		slog.Error("Logging the end of a command failed", "action_id", job.ID, "error", err)
	}
	outcome := audit.Success
	if stored.Status != StatusSuccess {
		outcome = audit.Failed
	}
	s.audit.Record(ctx, audit.Entry{Action: "command.run", Outcome: outcome, Server: job.Server, Details: map[string]any{"action_id": job.ID, "command": stored.Content,
		"purpose": stored.Purpose, "status": stored.Status, "exit_code": stored.ExitCode}})
	time.AfterFunc(keepFinished, func() { s.forget(job.ID) })
}

func (s *Service) forget(id uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.jobs, id)
}

// ErrGone is returned for a command whose output is no longer kept.
var ErrGone = core.NewError(http.StatusNotFound, "command_gone", "Command itu tidak dikenal, atau hasilnya sudah lebih dari satu jam")

// Job returns a command of the connection.
func (s *Service) Job(connectionID, id uuid.UUID) (*Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[id]
	if job == nil || job.Origin.Connection.ID != connectionID {
		return nil, ErrGone
	}
	return job, nil
}

// Stop ends a running command.
func (j *Job) Stop() { j.cancel(errInterrupted) }

func (j *Job) Status() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.row.Status
}

// Result is a command as an AI sees it.
type Result struct {
	Action          *Action
	Stdout, Stderr  string // the last part of each
	Truncated       bool   // the first part of one is gone
	RunningFor, Age time.Duration
}

// Result returns what is known now, with at most max bytes of each output.
func (j *Job) Result(max int) Result {
	j.mu.Lock()
	row := *j.row
	j.mu.Unlock()
	stdout, cutOut := j.stdout.last(max)
	stderr, cutErr := j.stderr.last(max)
	return Result{Action: View(&row), Stdout: stdout, Stderr: stderr, Truncated: cutOut || cutErr}
}

// Origin tells which AI runs the command that asks for sudo on a server.
func (s *Service) Origin(serverID uuid.UUID, id string) (core.Via, bool) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return core.Via{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[parsed]
	if job == nil || job.Server.ID != serverID {
		return core.Via{}, false
	}
	return job.Origin, true
}

// StopConnection ends every running command of a connection.
func (s *Service) StopConnection(id uuid.UUID) {
	s.stop(func(job *Job) bool { return job.Origin.Connection.ID == id })
}

func (s *Service) stop(which func(*Job) bool) {
	s.mu.Lock()
	var stopped []*Job
	for _, job := range s.jobs {
		if which(job) && job.Status() == StatusRunning {
			stopped = append(stopped, job)
		}
	}
	s.mu.Unlock()
	for _, job := range stopped {
		job.Stop()
	}
}

// Halt implements emergency.Halter.
func (s *Service) Halt(context.Context) error {
	s.stop(func(*Job) bool { return true })
	return nil
}

// Halted is empty: commands are not sessions.
func (s *Service) Halted(context.Context) []emergency.Item { return nil }

// tail keeps the last maxOutput bytes written to it.
type tail struct {
	mu   sync.Mutex
	data []byte
	lost bool
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if extra := len(t.data) - 2*maxOutput; extra > 0 { // not at every write
		t.data, t.lost = append([]byte(nil), t.data[len(t.data)-maxOutput:]...), true
	}
	return len(p), nil
}

func (t *tail) last(max int) (text string, cut bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	data, cut := t.data, t.lost
	if len(data) > max {
		data, cut = data[len(data)-max:], true
	}
	return strings.ToValidUTF8(string(data), "\uFFFD"), cut
}
