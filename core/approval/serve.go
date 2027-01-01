package approval

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_agent/izin"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
)

const (
	maxRequest  = 64 << 10
	readTimeout = 10 * time.Second
	// maxLifetime is how long a request may wait, whatever the server's clock says.
	maxLifetime = 10 * time.Minute
	// maxPending is per server, so a loop there cannot bury the real requests.
	maxPending = 50
	// comeBack is how long a caller may be away before its request is cancelled.
	// jentera-sudo tries again after one second when only the connection broke.
	comeBack = 3 * time.Second
)

// waiting is a pending request whose caller is connected or was a moment ago.
type waiting struct {
	done    chan struct{} // closed at the answer
	callers int
}

func (s *Service) join(id uuid.UUID) *waiting {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.waiting[id]
	if w == nil {
		w = &waiting{done: make(chan struct{})}
		s.waiting[id] = w
	}
	w.callers++
	return w
}

func (s *Service) leave(id uuid.UUID, w *waiting) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.callers--; w.callers == 0 && s.waiting[id] == w {
		delete(s.waiting, id)
	}
}

// answer wakes the callers of a request that is no longer pending.
func (s *Service) answer(id uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w := s.waiting[id]; w != nil {
		close(w.done)
		delete(s.waiting, id)
	}
}

// Serve answers one jentera-sudo call; it is the server package's SudoHandler. Without
// an answer jentera-sudo tries again until its request expires.
func (s *Service) Serve(ctx context.Context, server core.Ref, username string, clock time.Duration, conn net.Conn, linkDown <-chan struct{}) {
	raw, err := readLine(conn)
	if err != nil {
		return
	}
	row, err := s.receive(ctx, server, username, clock, raw)
	var refused *core.APIError
	if errors.As(err, &refused) {
		slog.Warn("Sudo request refused", "server_id", server.ID, "error", err)
		_ = reply(conn, izin.Reply{})
		return
	}
	if err != nil {
		slog.Error("Receiving a sudo request failed", "server_id", server.ID, "error", err)
		return
	}
	if row.Status == StatusPending && !s.await(ctx, row, conn, linkDown) {
		return
	}
	if err := s.deliver(ctx, row.ID, conn); err != nil {
		slog.Error("Answering a sudo request failed", "approval_id", row.ID, "error", err)
	}
}

// readLine reads the request without its newline. Connections forwarded over SSH have
// no deadlines, so a timer closes one that stays silent.
func readLine(conn net.Conn) ([]byte, error) {
	timer := time.AfterFunc(readTimeout, func() { _ = conn.Close() })
	defer timer.Stop()
	line, err := bufio.NewReader(io.LimitReader(conn, maxRequest+1)).ReadBytes('\n')
	return bytes.TrimSuffix(line, []byte("\n")), err
}

func reply(conn net.Conn, r izin.Reply) error {
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = conn.Write(append(line, '\n'))
	return err
}

func badRequest(why string) error { return core.NewError(400, "bad_request", why) }

// receive stores a new request, or finds the one it repeats.
func (s *Service) receive(ctx context.Context, server core.Ref, username string, clock time.Duration, raw []byte) (*Record, error) {
	// Fields that this version does not know are ignored: jentera-sudo is shared by all
	// Jenteras on the server and may be newer.
	var r izin.Request
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, badRequest("not a request")
	}
	switch {
	case r.JenteraID != s.servers.ID().String():
		return nil, badRequest("for another Jentera")
	case r.ServerID != server.ID.String(), r.User != username:
		return nil, badRequest("for another server or user")
	case len(r.Nonce) < 32 || len(r.Nonce) > 64 || len(r.Argv) == 0 || r.Exe == "":
		return nil, badRequest("incomplete")
	case slices.ContainsFunc(slices.Concat(r.Argv, r.WritableArgs, []string{r.Nonce, r.Exe, r.Reason}), func(text string) bool { return strings.ContainsRune(text, 0) }):
		return nil, badRequest("has a NUL")
	}

	row, err := s.repo.FindNonce(ctx, server.ID, r.Nonce)
	if err == nil {
		if !bytes.Equal(row.Raw, raw) {
			return nil, badRequest("changed since it was first sent")
		}
		if row.Status == StatusCancelled && time.Now().Before(row.ExpiresAt) {
			// The caller was only cut off for longer than comeBack.
			if _, err := s.repo.Move(ctx, row.ID, StatusCancelled, StatusPending); err != nil {
				return nil, err
			}
			return s.changed(ctx, row.ID)
		}
		return row, nil
	}
	if !errors.Is(err, core.ErrNotFound) {
		return nil, err
	}
	pending, err := s.repo.CountPending(ctx, server.ID)
	if err != nil {
		return nil, err
	}
	if pending >= maxPending {
		return nil, core.Conflict("too_many_requests", "too many pending requests")
	}

	now := time.Now()
	expires := time.Unix(r.ExpiresAt, 0).Add(-clock)
	if expires.After(now.Add(maxLifetime)) {
		expires = now.Add(maxLifetime)
	}
	if !expires.After(now) {
		return nil, badRequest("already expired")
	}
	row = &Record{ID: core.NewID(), ServerID: server.ID, ServerName: server.Name, Nonce: r.Nonce, Raw: raw, Username: r.User, Exe: r.Exe, Argv: r.Argv,
		Reason: r.Reason, WritableArgs: r.WritableArgs, Terminal: r.Terminal, Status: StatusPending, CreatedAt: now, ExpiresAt: expires}
	if row.WritableArgs == nil {
		row.WritableArgs = []string{}
	}
	origin := s.sessions.Origin(ctx, server.ID, r.SessionID, r.LoginID)
	row.SessionCheck = origin.Check
	if origin.Session != nil {
		row.SessionID, row.SessionName = &origin.Session.ID, &origin.Session.Name
	}
	if origin.Via.Connection.ID != uuid.Nil {
		row.ConnectionID, row.ConnectionName = &origin.Via.Connection.ID, &origin.Via.Connection.Name
	}
	if chat := origin.Via.Chat; chat != nil {
		row.ChatID, row.ChatName = &chat.ID, &chat.Name
		row.ActivityID, row.StepID = origin.Via.Activity, origin.Via.Step
		if a, err := s.audit.Latest(ctx, chat.ID); row.ActivityID == nil && err == nil && a != nil {
			row.ActivityID, row.StepID = &a.ID, a.StepID
		}
	}
	if err := s.repo.Create(ctx, row); err != nil {
		return nil, err
	}
	s.record(ctx, "sudo.request", audit.Success, row, map[string]any{"session_check": origin.Check})
	if row, err = s.changed(ctx, row.ID); err != nil {
		return nil, err
	}
	if row, err = s.applyRule(ctx, row); err != nil {
		return nil, err
	}
	if row.Status == StatusPending && s.onPending != nil && s.emergency.Check() == nil {
		s.onPending(ctx, View(row))
	}
	return row, nil
}

// applyRule approves the request when a person allowed exactly this command before. A
// request that did not come from a login of this Jentera is left to a person: the agents
// of other Jenteras on the server are the same OS user and can ask here too.
func (s *Service) applyRule(ctx context.Context, row *Record) (*Record, error) {
	if row.SessionCheck != "match" || s.approvable(ctx, row, true) != nil {
		return row, nil // a person has to look at it
	}
	rule, err := s.repo.FindRule(ctx, row.ServerID, row.Exe, row.Argv)
	if errors.Is(err, core.ErrNotFound) {
		return row, nil
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	row.Status, row.RuleID, row.DecidedAt = StatusApproved, &rule.ID, &now
	ok, err := s.repo.Decide(ctx, row, nil)
	if err != nil {
		return nil, err
	}
	if ok {
		s.record(ctx, "sudo.approve", audit.Success, row, map[string]any{"rule_id": rule.ID})
	}
	return s.changed(ctx, row.ID)
}

// await blocks until the request is answered. It returns false when the caller or the
// connection went away first; a caller that stays away cancels the request.
func (s *Service) await(ctx context.Context, row *Record, conn net.Conn, linkDown <-chan struct{}) bool {
	w := s.join(row.ID)
	defer s.leave(row.ID, w)
	// It may have been answered just before join.
	if now, err := s.repo.Find(ctx, row.ID); err != nil || now.Status != StatusPending {
		return err == nil
	}
	left := make(chan struct{})
	go func() {
		defer close(left)
		_, _ = io.Copy(io.Discard, conn)
	}()
	select {
	case <-w.done:
		return true
	case <-ctx.Done():
		return false
	case <-linkDown:
		return false // jentera-sudo is still waiting there
	case <-left:
	}
	select {
	case <-w.done:
		return false
	case <-ctx.Done():
		return false
	case <-linkDown:
		return false
	case <-time.After(comeBack):
	}
	s.mu.Lock()
	alone := w.callers == 1
	s.mu.Unlock()
	if !alone {
		return false
	}
	if ok, err := s.repo.Move(ctx, row.ID, StatusPending, StatusCancelled); err != nil || !ok {
		return false
	}
	s.record(ctx, "sudo.cancel", audit.Failed, row, nil)
	_, _ = s.changed(ctx, row.ID)
	return false
}

// deliver sends the decision, signed here and now: nothing that was signed is stored.
func (s *Service) deliver(ctx context.Context, id uuid.UUID, conn net.Conn) error {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return err
	}
	answer := izin.Reply{}
	if row.Status == StatusApproved && time.Now().Before(row.ExpiresAt) && s.emergency.Check() == nil {
		key, held, err := s.servers.Permit(ctx, row.ServerID)
		if err != nil {
			return err
		}
		if held == "" {
			answer = izin.Reply{Approve: true, Signature: izin.Sign(key, row.Raw, row.Terminal)}
		}
	}
	if err := reply(conn, answer); err != nil {
		return nil //nolint:nilerr // the caller left or comes back with the same request
	}
	if row.DecidedAt == nil {
		return nil
	}
	if err := s.repo.Delivered(ctx, id, time.Now()); err != nil {
		return err
	}
	_, err = s.changed(ctx, id)
	return err
}
