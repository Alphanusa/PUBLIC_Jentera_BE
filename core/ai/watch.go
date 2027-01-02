package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/core/terminal"
)

const (
	// lookEvery is how often the events of runs are read.
	lookEvery = 2 * time.Second
	// readMax is how much of one run is read at once.
	readMax = 1 << 20
)

// watch follows the runs of a server until all have ended.
func (s *Service) watch(serverID uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.watching[serverID] {
		return
	}
	s.watching[serverID] = true
	core.Background.Go("Following the AI agents failed", func() { s.keepWatching(serverID) })
}

func (s *Service) keepWatching(serverID uuid.UUID) {
	var conn *server.Conn
	var pc *pcEvents // of a Windows computer
	drop := func() {
		if pc != nil {
			_ = pc.files.Close()
			pc = nil
		}
		if conn != nil {
			_ = conn.Close()
			conn = nil
		}
	}
	defer drop()
	active := true
	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		}
		s.mu.Lock() // a run that starts now is either in the list or finds nobody watching
		runs, err := s.repo.Runs(s.ctx, RunFilter{ServerID: serverID, Active: &active}, 1000)
		if err == nil && len(runs) == 0 {
			delete(s.watching, serverID)
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		if err != nil {
			slog.Error("Reading the runs failed", "error", err)
			continue
		}
		if conn == nil && s.servers.Connected(serverID) {
			if conn, err = s.servers.Dial(s.ctx, serverID); err != nil {
				conn = nil
			}
		}
		news := map[uuid.UUID][]byte{}
		if conn != nil {
			if conn.Platform == server.PlatformWindows {
				if pc == nil {
					pc, err = openPC(s.ctx, conn)
				}
				if err == nil {
					news, err = pc.read(runs)
				}
			} else {
				news, err = readEvents(s.ctx, conn, runs)
			}
			if err != nil {
				drop() // the link broke; the next look tries again
			}
		}
		for i := range runs {
			s.advance(&runs[i], news[runs[i].ID], conn)
		}
	}
}

// readEvents returns the whole lines that were added to the events of each run.
func readEvents(ctx context.Context, conn *server.Conn, runs []RunRecord) (map[uuid.UUID][]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	script := ""
	for _, r := range runs {
		script += `printf '\n=` + r.ID.String() + `\n'; tail -c +` + strconv.FormatInt(r.ReadBytes+1, 10) + ` "$HOME/.jentera/runs/` + r.ID.String() + `/events" 2>/dev/null | head -c ` + strconv.Itoa(readMax) + "\n"
	}
	out, err := output(ctx, conn, server.ExecInput{Script: script + "printf '\\n='"})
	if err != nil {
		return nil, err
	}
	news := map[uuid.UUID][]byte{}
	for part := range strings.SplitSeq(out, "\n=") {
		name, text, _ := strings.Cut(part, "\n")
		id, err := uuid.Parse(name)
		if err != nil {
			continue
		}
		news[id] = wholeLines([]byte(text))
	}
	return news, nil
}

// wholeLines leaves out the end of text that is still being written.
func wholeLines(text []byte) []byte {
	end := bytes.LastIndexByte(text, '\n') + 1
	if end == 0 && len(text) >= readMax { // one line that never fits
		end = len(text)
	}
	return text[:end]
}

// advance changes a run by its new events and by the state of its terminal.
func (s *Service) advance(r *RunRecord, news []byte, conn *server.Conn) {
	s.mu.Lock()
	f := s.followed[r.ID]
	if f == nil {
		f = &follower{}
		s.followed[r.ID] = f
	}
	was, now := *r, time.Now()
	for line := range bytes.Lines(news) {
		var e event
		if json.Unmarshal(line, &e) == nil {
			r.apply(&e, f, now)
		}
	}
	r.ReadBytes += int64(len(news))
	limits := f.limits
	f.limits = nil
	ended := false
	switch {
	case r.SessionID == nil: // being started
		if now.Sub(r.StartedAt) < 5*time.Minute {
			break
		}
		ended = true
	case r.SessionStatus == terminal.StatusEnded:
		ended = len(news) == 0 // else there may be more to read
	case conn != nil && r.State != Unknown:
		r.quiet(f, now)
	}
	if ended {
		r.finish(now)
		delete(s.followed, r.ID)
	}
	s.mu.Unlock()

	if ended {
		s.endActivity(s.ctx, r)
	}
	if limits != nil {
		if a, err := s.repo.Account(s.ctx, r.AccountID); err == nil && a.Limits != nil {
			limits.Models = a.Limits.Models // the status line does not tell them
		}
		if err := s.repo.UpdateAccount(s.ctx, &AccountRecord{ID: r.AccountID, Limits: limits}, "limits"); err != nil {
			slog.Error("Storing the limits of an account failed", "error", err)
		}
	}
	turned := r.Turns != was.Turns
	if len(news) == 0 && r.State == was.State && !ended {
		return
	}
	if turned && r.Problem == nil && conn.Platform != server.PlatformWindows { // after a turn that was stopped, a skill may be half written
		s.takeSkills(conn, r)
	}
	if err := s.repo.UpdateRun(s.ctx, r, "state", "state_at", "model_used", "conversation", "message", "results", "problem", "turns", "input_tokens", "output_tokens", "cached_tokens",
		"cost_usd", "measured_at", "read_bytes", "exit_code", "ended_at"); err != nil {
		slog.Error("Storing a run failed", "error", err)
		return
	}
	if r.State == LoggedOut && was.State != LoggedOut {
		s.loggedOut(r)
	}
	moved := r.State != was.State || turned || ended
	if moved || !same(r.ModelUsed, was.ModelUsed) || limits != nil {
		s.runChanged(s.ctx, r)
	}
	if moved {
		for _, f := range s.onRun {
			f(s.ctx, r)
		}
	}
	if r.Provider == Codex && (turned || r.State == Limited && was.State != Limited) {
		s.checkSoon(r.AccountID) // only Codex itself tells of its limits
	}
}

func same[T comparable](a, b *T) bool { return a == b || a != nil && b != nil && *a == *b }

// loggedOut remembers that the provider refused the login, whatever the program says.
func (s *Service) loggedOut(r *RunRecord) {
	install, err := s.repo.Install(s.ctx, r.AccountID, r.ServerID)
	if err != nil {
		return
	}
	now := time.Now()
	install.Status, install.CheckedAt = Expired, &now
	if err := s.repo.SaveInstall(s.ctx, install, "status", "checked_at"); err != nil {
		slog.Error("Storing a lost login failed", "error", err)
	}
}

// runChanged tells everybody about a run.
func (s *Service) runChanged(ctx context.Context, r *RunRecord) {
	s.mu.Lock()
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
	if r.SessionID != nil {
		s.terminals.Refresh(ctx, r.SessionID)
	}
	s.Changed(ctx, r.AccountID)
}

// Prompted notes that a prompt was typed for the agent of a session, so that a wait right
// after it does not see the end of the turn before.
func (s *Service) Prompted(ctx context.Context, r *RunRecord) error {
	now := time.Now()
	r.State, r.StateAt = Working, now
	s.mu.Lock()
	f := s.followed[r.ID]
	if f == nil {
		f = &follower{}
		s.followed[r.ID] = f
	}
	f.sent = now
	s.mu.Unlock()
	if err := s.repo.UpdateRun(ctx, r, "state", "state_at"); err != nil {
		return err
	}
	s.runChanged(ctx, r)
	return nil
}

// OfMCPToken returns the run whose token this is, by the hash, or core.ErrNotFound when
// there is none or it ended.
func (s *Service) OfMCPToken(ctx context.Context, hash []byte) (*RunRecord, error) {
	active := true
	runs, err := s.repo.Runs(ctx, RunFilter{Active: &active, MCPToken: hash}, 1)
	if err != nil {
		return nil, err
	}
	if len(runs) == 0 || runs[0].SessionStatus == terminal.StatusEnded {
		return nil, core.ErrNotFound
	}
	return &runs[0], nil
}

// OfSession returns the run of a session, or core.ErrNotFound for a plain terminal.
func (s *Service) OfSession(ctx context.Context, sessionID uuid.UUID) (*RunRecord, error) {
	runs, err := s.repo.Runs(ctx, RunFilter{SessionIDs: []uuid.UUID{sessionID}}, 1)
	if err != nil {
		return nil, err
	}
	if len(runs) == 0 {
		return nil, core.ErrNotFound
	}
	return &runs[0], nil
}

// OfChat returns the runs that a chat leads and that have not ended, those of its tasks
// included.
func (s *Service) OfChat(ctx context.Context, chatID uuid.UUID) ([]RunRecord, error) {
	active := true
	return s.repo.Runs(ctx, RunFilter{LeaderID: chatID, Active: &active}, 100)
}

// Agents returns the runs of sessions, for the terminals.
func (s *Service) Agents(ctx context.Context, sessionIDs []uuid.UUID) (map[uuid.UUID]any, error) {
	if len(sessionIDs) == 0 {
		return nil, nil
	}
	runs, err := s.repo.Runs(ctx, RunFilter{SessionIDs: sessionIDs}, len(sessionIDs))
	if err != nil {
		return nil, err
	}
	agents := map[uuid.UUID]any{}
	for i := range runs {
		agents[*runs[i].SessionID] = ViewRun(&runs[i])
	}
	return agents, nil
}

// Busy reports whether an agent works by itself, so that nobody has to look at it.
func (r *RunRecord) Busy() bool {
	return r.EndedAt == nil && (r.State == Starting || r.State == Working)
}

// Wait returns the run of a session once it is not busy, or when ctx ends.
func (s *Service) Wait(ctx context.Context, sessionID uuid.UUID) (*RunRecord, error) {
	for {
		s.mu.Lock()
		changed := s.changed
		s.mu.Unlock()
		r, err := s.OfSession(context.WithoutCancel(ctx), sessionID)
		if err != nil || !r.Busy() {
			return r, err
		}
		select {
		case <-changed:
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return r, nil
			}
			return r, ctx.Err()
		}
	}
}
