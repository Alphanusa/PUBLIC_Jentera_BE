package terminal

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"log/slog"

	"golang.org/x/crypto/ssh"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/recording"
	"github.com/alphanusa/public_jentera_be/core/server"
)

const (
	// activityEvery is how often the time of the last output is stored.
	activityEvery = 10 * time.Second
	inputTimeout  = 5 * time.Second
	// retryEvery is how often a disconnected terminal tries again. It costs little: Dial
	// refuses at once while the server itself is disconnected.
	retryEvery = 2 * time.Second
)

// Terminal is a session in memory: its output, its connection, and its row.
type Terminal struct {
	svc      *Service
	recorder *recording.Recorder
	Stream   string // names the buffer; offsets of another stream mean nothing

	// saving keeps the writes of row in the order of its changes.
	saving sync.Mutex

	mu         sync.Mutex
	row        Record
	out        buffer
	revision   int           // counts changes of row that browsers must see
	changed    chan struct{} // closed and replaced at every output and change
	shell      *ssh.Session  // nil while disconnected
	client     *server.Conn
	received   uint64 // output of the terminal so far, as its PC counts it
	input      chan []byte
	terminated bool
	gone       bool   // the server was deleted
	halted     string // how the last emergency stop went here, "" when it was not running
}

func newTerminal(svc *Service, row Record) *Terminal {
	return &Terminal{svc: svc, recorder: svc.recordings.Recorder(row.ID, row.Cols, row.Rows), Stream: core.NewID().String(), row: row, changed: make(chan struct{})}
}

func (t *Terminal) signal() {
	close(t.changed)
	t.changed = make(chan struct{})
}

// Session returns the session as it is now.
func (t *Terminal) Session() *Session {
	t.mu.Lock()
	row := t.row
	t.mu.Unlock()
	return t.svc.view(row)
}

// update changes the row, stores it, and tells the browsers. change returns an error
// to change nothing.
func (t *Terminal) update(ctx context.Context, change func(*Record) error) error {
	t.saving.Lock()
	defer t.saving.Unlock()
	t.mu.Lock()
	before := t.row
	if err := change(&t.row); err != nil {
		t.row = before
		t.mu.Unlock()
		return err
	}
	row := t.row
	if before.Cols != row.Cols || before.Rows != row.Rows {
		t.recorder.Resize(row.Cols, row.Rows)
	}
	t.revision++
	t.signal()
	t.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := t.svc.repo.Save(ctx, &row)
	t.svc.publish(&row)
	return err
}

// must is update for changes that already happened on the server.
func (t *Terminal) must(ctx context.Context, change func(*Record)) {
	err := t.update(ctx, func(row *Record) error { change(row); return nil })
	if err != nil {
		slog.Error("Saving a session failed", "session_id", t.row.ID, "error", err)
	}
}

// start opens the PTY on client and runs command in it.
func (t *Terminal) start(client *server.Conn, command string) error {
	shell, err := client.NewSession()
	if err != nil {
		return err
	}
	t.mu.Lock()
	cols, rows := t.row.Cols, t.row.Rows
	t.mu.Unlock()
	stdin, err := shell.StdinPipe()
	if err == nil {
		shell.Stdout = output{t}
		err = shell.RequestPty("xterm-256color", rows, cols, ssh.TerminalModes{})
	}
	if err == nil {
		err = shell.Start(command)
	}
	if err != nil {
		_ = shell.Close()
		return err
	}
	input := make(chan []byte, 64)
	t.mu.Lock()
	t.client, t.shell, t.input = client, shell, input
	resized := cols != t.row.Cols || rows != t.row.Rows
	cols, rows = t.row.Cols, t.row.Rows
	t.mu.Unlock()
	if resized { // while the PTY was being opened
		_ = shell.WindowChange(rows, cols)
	}
	go func() {
		// One writer, so a program that does not read its input holds up neither the
		// browsers nor each other's keys.
		for p := range input {
			if _, err := stdin.Write(p); err != nil {
				_ = shell.Close()
				for range input { //nolint:revive // drain until detach closes it
				}
				return
			}
		}
	}()
	return nil
}

// output is what comes from the terminal itself.
type output struct{ t *Terminal }

func (o output) Write(p []byte) (int, error) {
	o.t.mu.Lock()
	o.t.received += uint64(len(p))
	o.t.mu.Unlock()
	o.t.recorder.Output(p)
	return writer(o).Write(p)
}

// writer appends to the buffer that browsers see.
type writer struct{ t *Terminal }

func (w writer) Write(p []byte) (int, error) {
	t := w.t
	now := time.Now()
	t.mu.Lock()
	t.out.write(p)
	stale := now.Sub(t.row.LastActivityAt) > activityEvery
	if stale {
		t.row.LastActivityAt = now
		t.row.Recording = t.row.Recording || t.recorder.On()
	}
	t.signal()
	t.mu.Unlock()
	if stale {
		go t.must(t.svc.ctx, func(*Record) {})
	}
	return len(p), nil
}

// wait blocks until the PTY ends. lost is true when the connection broke, so nobody
// knows how the terminal is doing.
func (t *Terminal) wait() (code int, lost bool) {
	t.mu.Lock()
	shell := t.shell
	t.mu.Unlock()
	err := shell.Wait()
	t.mu.Lock()
	close(t.input)
	t.shell, t.input = nil, nil
	t.mu.Unlock()
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		return exit.ExitStatus(), false
	}
	return 0, err != nil
}

// follow lives as long as the session: it waits for the PTY to end, finds out why, and
// attaches to tmux again when only the connection was lost. attached says that start
// already succeeded.
func (t *Terminal) follow(ctx context.Context, attached bool) {
	defer t.recorder.Flush()
	id, m := t.row.ID.String(), machineOf(t.row.ServerPlatform)
	for {
		if attached {
			code, lost := t.wait()
			t.mu.Lock()
			client, terminated, persistent := t.client, t.terminated, t.row.Persistent
			t.mu.Unlock()
			if ctx.Err() != nil {
				_ = client.Close()
				return // Jentera is stopping; Start sorts it out next time.
			}
			ended, reason := !lost, "exited"
			switch {
			case persistent && !lost:
				check, cancel := context.WithTimeout(ctx, 10*time.Second)
				ended, reason = m.over(check, client, id, code)
				cancel()
			case !persistent && lost:
				ended, reason = true, "connection_lost"
			}
			_ = client.Close()
			if ended {
				if terminated {
					reason = "terminated"
				}
				t.end(ctx, reason)
				return
			}
			// Lost, or perhaps not over: look again below.
			if t.disconnected(ctx) {
				t.svc.servers.Changed(ctx, t.row.ServerID)
			}
			attached = false
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryEvery):
		}
		client, err := t.svc.servers.Dial(ctx, t.row.ServerID)
		if err != nil {
			continue
		}
		check, cancel := context.WithTimeout(ctx, 10*time.Second)
		command, exists, err := m.attach(check, client, t)
		cancel()
		if err == nil && !exists {
			_ = client.Close()
			reason := "not_found"
			t.mu.Lock()
			if t.terminated {
				reason = "terminated"
			}
			t.mu.Unlock()
			t.end(ctx, reason)
			return
		}
		if err == nil {
			err = t.start(client, command)
		}
		if err != nil {
			slog.Warn("Attaching to a session failed", "session_id", id, "error", err)
			_ = client.Close()
			continue
		}
		attached = true
		t.must(ctx, func(row *Record) { row.Status = StatusRunning })
		t.halt(ctx)
		t.haltedChanged(ctx)
	}
}

func (t *Terminal) haltedChanged(ctx context.Context) {
	t.mu.Lock()
	halted := t.halted != ""
	t.mu.Unlock()
	if halted {
		t.svc.halting(ctx)
	}
}

// local applies what the PC says about control from its side.
func (t *Terminal) local(ctx context.Context, c server.LocalControl) {
	taken := false
	unchanged := errors.New("unchanged")
	err := t.update(ctx, func(row *Record) error {
		if row.Status == StatusEnded || row.ControlLocal == c.Local && (!c.Local || row.Cols == c.Cols && row.Rows == c.Rows) {
			return unchanged
		}
		taken = c.Local && !row.ControlLocal
		row.release()
		if row.ControlLocal = c.Local; c.Local {
			row.ControlID, row.ControlName, row.ControlKind, row.ControlSince = nil, nil, nil, nil
			if c.Cols >= 2 && c.Rows >= 1 {
				row.Cols, row.Rows = min(c.Cols, 500), min(c.Rows, 200)
			}
		}
		if taken {
			now := time.Now()
			row.ControlSince = &now
		}
		return nil
	})
	if err != nil && !errors.Is(err, unchanged) {
		slog.Error("Saving a session failed", "session_id", t.row.ID, "error", err)
	}
	if taken {
		t.svc.audit.Record(ctx, audit.Entry{Action: "session.control_take", Server: t.server(), Session: t.ref(), Details: map[string]any{"local": true}})
	}
}

// disconnected marks the session and reports whether it was running.
func (t *Terminal) disconnected(ctx context.Context) (changed bool) {
	t.must(ctx, func(row *Record) {
		changed = row.Status != StatusDisconnected
		row.Status = StatusDisconnected
	})
	return changed
}

func (t *Terminal) end(ctx context.Context, reason string) {
	now := time.Now()
	t.must(ctx, func(row *Record) {
		row.Status, row.EndedReason, row.EndedAt = StatusEnded, &reason, &now
		row.ControlID, row.ControlName, row.ControlKind, row.ControlSince, row.ControlLocal = nil, nil, nil, nil, false
	})
	t.mu.Lock()
	terminated := t.terminated
	t.mu.Unlock()
	if !terminated { // Terminate recorded who did that
		t.svc.audit.Record(ctx, audit.Entry{Action: "session.end", Server: t.server(), Session: t.ref(), Details: map[string]any{"reason": reason}})
	}
	t.svc.servers.Changed(ctx, t.row.ServerID)
	t.haltedChanged(ctx)
	t.svc.ended(ctx, t.row.ID)
	t.svc.forget(t)
}

func (t *Terminal) empty() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.out.end() == 0
}

func (t *Terminal) ref() core.Ref    { return core.Ref{ID: t.row.ID, Name: t.row.Name} }
func (t *Terminal) server() core.Ref { return core.Ref{ID: t.row.ServerID, Name: t.row.ServerName} }

var (
	errNotInControl = core.Conflict("not_in_control", "Kamu tidak sedang memegang kendali")
	errNotRunning   = core.Conflict("not_running", "Terminal sedang tidak tersambung")
)

// Input types p into the terminal for holder, a user or a chat, who must hold control.
func (t *Terminal) Input(holder core.Ref, p []byte) error {
	return t.send(p, func() error {
		if t.row.ControlID == nil || *t.row.ControlID != holder.ID {
			return errNotInControl
		}
		return nil
	})
}

// send queues p. The check and the queueing are one step, so nothing typed after a
// takeover can still get in.
func (t *Terminal) send(p []byte, allowed func() error) error {
	deadline := time.Now().Add(inputTimeout)
	for {
		t.mu.Lock()
		if err := allowed(); err != nil {
			t.mu.Unlock()
			return err
		}
		if t.input == nil {
			t.mu.Unlock()
			return errNotRunning
		}
		select {
		case t.input <- p:
			t.mu.Unlock()
			return nil
		default: // the program is slow to read
		}
		t.mu.Unlock()
		if time.Now().After(deadline) {
			return errNotRunning
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Resize changes the size for holder, who must hold control.
func (t *Terminal) Resize(ctx context.Context, holder core.Ref, cols, rows int) error {
	var shell *ssh.Session
	unchanged := errors.New("same size")
	err := t.update(ctx, func(row *Record) error {
		if row.ControlID == nil || *row.ControlID != holder.ID {
			return errNotInControl
		}
		if row.Cols == cols && row.Rows == rows {
			return unchanged
		}
		row.Cols, row.Rows, shell = cols, rows, t.shell
		return nil
	})
	if errors.Is(err, unchanged) {
		return nil
	}
	if shell != nil {
		if e := shell.WindowChange(rows, cols); e != nil && !errors.Is(e, io.EOF) {
			slog.Debug("Resizing a terminal failed", "error", e)
		}
	}
	return err
}

// ErrGone is returned by Next once the server was deleted.
var ErrGone = errors.New("session deleted")

// Update is what a browser has to be sent next.
type Update struct {
	Output  []byte
	Offset  uint64 // of Output[0]
	Session *Session
	// Lost is true when the output from the wanted offset is gone. Offset and End are
	// then where the buffer starts and ends.
	Lost bool
	End  uint64
}

// Position returns where to start for a browser that already has the output of stream
// up to after, and whether that continues what it has.
func (t *Terminal) Position(stream string, after uint64) (offset, end uint64, continues bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if stream == t.Stream && after >= t.out.start && after <= t.out.end() {
		return after, t.out.end(), true
	}
	return t.out.start, t.out.end(), false
}

// Next waits for output after offset or a change after revision.
func (t *Terminal) Next(ctx context.Context, offset uint64, revision int) (Update, int, error) {
	const chunk = 64 << 10
	for {
		t.mu.Lock()
		changed := t.changed
		if t.gone {
			t.mu.Unlock()
			return Update{}, revision, ErrGone
		}
		if t.revision != revision {
			row, now := t.row, t.revision
			t.mu.Unlock()
			return Update{Session: t.svc.view(row)}, now, nil
		}
		output, ok := t.out.read(offset, chunk)
		start, end := t.out.start, t.out.end()
		t.mu.Unlock()
		if !ok {
			return Update{Lost: true, Offset: start, End: end}, revision, nil
		}
		if len(output) > 0 {
			return Update{Output: output, Offset: offset}, revision, nil
		}
		select {
		case <-ctx.Done():
			return Update{}, revision, ctx.Err()
		case <-changed:
		}
	}
}

// Snapshot returns the session and its revision for Next.
func (t *Terminal) Snapshot() (*Session, int) {
	t.mu.Lock()
	row, revision := t.row, t.revision
	t.mu.Unlock()
	return t.svc.view(row), revision
}
