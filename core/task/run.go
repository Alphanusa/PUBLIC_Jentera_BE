package task

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/action"
	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/terminal"
)

const (
	// lookEvery is for what no event tells. Everything else is looked at right away.
	lookEvery = 15 * time.Second
	// checkFor is how long the command that checks a task may take.
	checkFor = 30 * time.Minute
	// keepOutput is how much of the output of that command is kept, in characters.
	keepOutput = 4000
	// noRoom is how long a task waits after a server had too many sessions.
	noRoom = time.Minute
	// noTurn is after how long a check that has not begun is shown as waiting for its turn.
	noTurn = 2 * time.Second
	// settle is how long an agent may stay idle after its start, before its first turn.
	settle = 20 * time.Second
)

// Start runs the tasks until ctx ends. Call it after the AI accounts and the terminals
// have started.
func (s *Service) Start(ctx context.Context) error {
	s.ctx = ctx
	lists, err := s.Repo.Open(ctx)
	if err != nil {
		return err
	}
	for i := range lists {
		err := s.change(ctx, lists[i].ID, func(_ *ListRecord, tasks []Record) error {
			for j := range tasks {
				// Its command ended with the last process. One that still waited for its turn
				// had not begun, so follow starts it again.
				if tasks[j].Status == Checking && tasks[j].WaitingFor == nil {
					s.checked(&tasks[j], nil, "", "Jentera dimulai ulang saat pemeriksaan berjalan, jadi hasilnya tidak pasti")
					if err := s.Repo.SaveTask(ctx, &tasks[j]); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	core.Background.Go("Running the tasks failed", s.loop)
	return nil
}

// Kick looks at the tasks now.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default: // about to look already
	}
}

func (s *Service) loop() {
	// Agents, accounts, control of a terminal, servers, and the emergency stop: every
	// change that a task can wait for is an event.
	core.Background.Go("Following the events for the tasks failed", func() {
		for s.ctx.Err() == nil {
			events, end := s.Events.Subscribe()
			for open := true; open; {
				var e core.Event
				select {
				case e, open = <-events:
					if kind, _, _ := strings.Cut(e.Type, "."); kind == "session" || kind == "ai_account" || kind == "server" || kind == "emergency" || kind == "connection" || kind == "access_request" {
						s.Kick()
					}
				case <-s.ctx.Done():
					open = false
				}
			}
			end()
		}
	})
	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.kick:
		case <-tick.C:
		}
		if err := s.look(s.ctx); err != nil && s.ctx.Err() == nil {
			slog.Error("Looking at the tasks failed", "error", err)
		}
	}
}

// look follows the running tasks and starts those that can start.
func (s *Service) look(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	lists, err := s.Repo.Open(ctx)
	if err != nil || len(lists) == 0 {
		return err
	}
	var errs []error
	for i := range lists {
		errs = append(errs, s.advance(ctx, &lists[i]))
	}
	return errors.Join(errs...)
}

func (s *Service) advance(ctx context.Context, l *ListRecord) error {
	tasks, err := s.Repo.Tasks(ctx, []uuid.UUID{l.ID})
	if err != nil {
		return err
	}
	grant, err := s.Connections.Look(ctx, l.ConnectionID)
	if errors.Is(err, core.ErrNotFound) {
		grant = nil
	} else if err != nil {
		return err
	}
	var ids []uuid.UUID
	for i := range tasks {
		if tasks[i].Status == Running || tasks[i].Status == WaitingInput || tasks[i].Status == WaitingLogin {
			ids = append(ids, tasks[i].ID)
		}
	}
	runs, err := s.AI.OfTasks(ctx, ids)
	if err != nil {
		return err
	}

	stopped, changed := s.Emergency.Check() != nil, false
	store := func(t *Record, was string) error {
		changed = true
		if err := s.Repo.SaveTask(ctx, t); err != nil {
			return err
		}
		if t.Status != was {
			s.notify(ctx, l, t)
		}
		return nil
	}
	busy, done := 0, map[uuid.UUID]bool{}
	for i := range tasks {
		t := &tasks[i]
		if _, starts := s.starting[t.ID]; !starts && !stopped {
			was, why, waits := t.Status, t.Error, t.WaitingFor
			if err := s.follow(ctx, l, t, grant, ofTask(runs, t.ID)); err != nil {
				return err
			}
			if t.Status != was || !same(t.Error, why) || !same(t.WaitingFor, waits) {
				if err := store(t, was); err != nil {
					return err
				}
			}
		}
		done[t.ID] = t.Status == Done
		if t.Status == Running || t.Status == WaitingInput || t.Status == Checking {
			busy++
		}
	}
	for i := range tasks {
		t := &tasks[i]
		if t.Status != Queued {
			continue
		}
		asked := t.ApprovalID
		account, why, err := s.waits(ctx, l, t, grant, done, busy, stopped)
		if err != nil {
			return err
		}
		if why == "" {
			busy++
			if err := s.begin(ctx, l, t, grant, account); err != nil {
				return err
			}
			changed = true
			continue
		}
		if why == WaitingLogin {
			t.Status, t.WaitingFor, t.Error = WaitingLogin, nil, text("Akun "+t.AccountName+" belum login di server "+t.ServerName)
			if err := store(t, Queued); err != nil {
				return err
			}
		} else if why == Failed {
			t.WaitingFor = nil
			t.fail("Pemakaian profil " + t.AccountName + " untuk tugas ini ditolak")
			if err := store(t, Queued); err != nil {
				return err
			}
		} else if t.WaitingFor == nil || *t.WaitingFor != why || !same(t.ApprovalID, asked) {
			t.WaitingFor = &why
			if err := store(t, Queued); err != nil {
				return err
			}
		}
	}
	if !changed {
		return nil
	}
	return s.save(ctx, l, tasks)
}

func same[T comparable](a, b *T) bool { return a == b || a != nil && b != nil && *a == *b }

func (s *Service) notify(ctx context.Context, l *ListRecord, t *Record) {
	if t != nil && !t.Needs() {
		return
	}
	if grant, err := s.Connections.Look(ctx, l.ConnectionID); err == nil {
		s.Notify(ctx, grant.Connection.OwnerID, l, t)
	}
}

// mayUse tells what an account that has to be asked for makes the task wait for: "" for
// nothing, and Failed when a person said no.
func (s *Service) mayUse(ctx context.Context, l *ListRecord, t *Record, g *connection.Grant, account *ai.AccountRecord) (why string, err error) {
	if !account.AskFirst || t.ApprovedAccountID != nil && *t.ApprovedAccountID == account.ID {
		return "", nil
	}
	if t.ApprovalID != nil {
		r, err := s.Connections.AccessStatus(ctx, g, *t.ApprovalID)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return "", err
		}
		if err == nil && r.Account != nil && r.Account.ID == account.ID {
			switch r.Status {
			case connection.StatusPending:
				return ForApproval, nil
			case connection.StatusApproved:
				t.ApprovalID, t.ApprovedAccountID = nil, &account.ID
				return "", nil
			case connection.StatusDenied:
				return Failed, nil
			}
		}
		if err := s.unask(ctx, t); err != nil { // it was about the other account
			return "", err
		}
	}
	r, err := s.Connections.RequestAccess(acting(ctx, l, g), g, &core.Ref{ID: l.ChatID, Name: l.ChatLabel}, connection.Ask{Kind: connection.KindAccount,
		Object: &core.Ref{ID: account.ID, Name: account.Label}, Server: &core.Ref{ID: t.ServerID, Name: t.ServerName}, Folder: &t.WorkingDirectory,
		Task: &core.Ref{ID: t.ID, Name: t.Title}, Reason: t.AccountReason})
	if core.ErrorCode(err) == "too_many_requests" {
		return ForApproval, nil // the next look tries again
	}
	if err != nil {
		return "", err
	}
	t.ApprovalID = &r.ID
	return ForApproval, nil
}

// unask takes back the open question of a task. The caller stores the task.
func (s *Service) unask(ctx context.Context, t *Record) error {
	if t.ApprovalID == nil {
		return nil
	}
	id := *t.ApprovalID
	t.ApprovalID = nil
	return s.Connections.Withdraw(ctx, id)
}

// waits tells why a queued task cannot start now, or with which account it can.
func (s *Service) waits(ctx context.Context, l *ListRecord, t *Record, g *connection.Grant, done map[uuid.UUID]bool, busy int, stopped bool) (account uuid.UUID, why string, err error) {
	switch {
	case stopped:
		return account, ForAI, nil
	case l.Status == Paused:
		return account, ForResume, nil
	}
	for _, id := range t.DependsOn {
		if !done[id] {
			return account, ForTasks, nil
		}
	}
	if g == nil {
		return account, ForAccess, nil
	}
	chosen, err := s.allowed(ctx, g, t, t.AccountID)
	if err != nil {
		var known *core.APIError
		if errors.As(err, &known) {
			return account, ForAccess, nil
		}
		return account, "", err
	}
	// As early as possible: the person who has to answer may be away later.
	if why, err := s.mayUse(ctx, l, t, g, chosen); err != nil || why != "" {
		return account, why, err
	}
	switch {
	case !s.Servers.Connected(t.ServerID):
		return account, ForServer, nil
	case busy >= l.MaxParallel || time.Now().Before(s.later[t.ID]):
		return account, ForParallel, nil
	}
	// The backup is for when the account has no free session, and for nothing else.
	full, err := s.full(ctx, t.AccountID)
	if err != nil {
		return account, "", err
	}
	if !full {
		ready, err := s.AI.Ready(ctx, t.AccountID, t.ServerID, nil)
		if err == nil && !ready {
			return account, WaitingLogin, nil
		}
		return t.AccountID, "", err
	}
	if t.BackupAccountID != nil {
		if backup, err := s.allowed(ctx, g, t, *t.BackupAccountID); err == nil {
			full, err := s.full(ctx, *t.BackupAccountID)
			if err != nil {
				return account, "", err
			}
			if ready, err := s.AI.Ready(ctx, *t.BackupAccountID, t.ServerID, nil); err == nil && ready && !full {
				why, err := s.mayUse(ctx, l, t, g, backup)
				if err != nil || why == ForApproval {
					return account, why, err
				}
				if why == "" {
					return *t.BackupAccountID, "", nil
				}
			}
		}
	}
	return account, ForAccount, nil
}

// full counts what starts now too.
func (s *Service) full(ctx context.Context, account uuid.UUID) (bool, error) {
	for _, other := range s.starting {
		if other == account { // the next look knows more
			return true, nil
		}
	}
	return s.AI.Full(ctx, account)
}

// acting is a context for what Jentera does for the chat that made the list.
func acting(ctx context.Context, l *ListRecord, g *connection.Grant) context.Context {
	ctx = core.WithActor(ctx, core.Ref{ID: g.Connection.OwnerID, Name: g.Connection.OwnerName})
	return core.WithVia(ctx, core.Via{Connection: g.Ref(), Chat: &core.Ref{ID: l.ChatID, Name: l.ChatLabel}, Activity: l.ActivityID})
}

// before tells the agent of a task what the agents before it left behind: those of the
// tasks that it waited for, and of its own earlier attempts.
func (s *Service) before(ctx context.Context, t *Record) (string, error) {
	tasks, err := s.Repo.Tasks(ctx, []uuid.UUID{t.ListID})
	if err != nil {
		return "", err
	}
	runs, err := s.AI.OfTasks(ctx, append([]uuid.UUID{t.ID}, t.DependsOn...))
	if err != nil {
		return "", err
	}
	text := ""
	for i := range tasks {
		from := &tasks[i]
		results := ai.Results(ofTask(runs, from.ID))
		if len(results) == 0 {
			continue
		}
		name := "Tugas \"" + from.Title + "\""
		if from.ID == t.ID {
			name = "Percobaan sebelumnya dari tugas ini"
		}
		text += "\n\n" + name + ", di server " + from.ServerName + ", folder " + from.WorkingDirectory
		if from.Branch != nil {
			text += ", branch " + *from.Branch
		}
		for _, r := range results {
			text += "\n- " + r.Kind + ": " + r.Text
		}
	}
	if text == "" {
		return "", nil
	}
	return "Hasil dari agent sebelumnya, menurut laporannya sendiri. Periksa dulu yang kamu pakai." + text, nil
}

// prompt is what the agent of the next attempt reads, with the text of before. A
// conversation that goes on knows the task already.
func (t *Record) prompt(before string) string {
	if t.Conversation != "" {
		if t.Note != "" {
			return t.Note
		}
		return "Lanjutkan tugas ini. Periksa dulu apa yang sudah selesai."
	}
	parts := []string{}
	if t.Instructions != "" {
		parts = append(parts, t.Instructions)
	}
	if t.InstructionsFile != nil {
		parts = append(parts, "Baca file "+*t.InstructionsFile+" dan kerjakan isinya.")
	}
	if t.Criteria != "" {
		parts = append(parts, "Selesai kalau:\n"+t.Criteria)
	}
	if before != "" {
		parts = append(parts, before)
	}
	if t.Note != "" {
		parts = append(parts, "Dari percobaan sebelumnya:\n"+t.Note)
	}
	return strings.Join(parts, "\n\n")
}

// begin starts the agent of a task. The caller holds mu and stores the list.
func (s *Service) begin(ctx context.Context, l *ListRecord, t *Record, g *connection.Grant, account uuid.UUID) error {
	if err := s.unask(ctx, t); err != nil { // about an account that it does not need now
		return err
	}
	now := time.Now()
	t.Status, t.WaitingFor, t.Error, t.TriedAt = Running, nil, nil, &now
	t.Attempt++
	if t.StartedAt == nil {
		t.StartedAt = &now
	}
	if err := s.Repo.SaveTask(ctx, t); err != nil {
		return err
	}
	s.starting[t.ID] = account
	list, task := *l, *t
	core.Background.Go("Starting a task failed", func() { s.start(acting(s.ctx, &list, g), task, g, account) })
	return nil
}

func (s *Service) start(ctx context.Context, t Record, g *connection.Grant, account uuid.UUID) {
	effort := ""
	if t.Effort != nil {
		effort = *t.Effort
	}
	ids := make([]uuid.UUID, len(t.MCPs))
	for i, m := range t.MCPs {
		ids[i] = m.ID
	}
	var session *terminal.Session
	var skills []ai.Skill
	before, err := s.before(ctx, &t)
	prompt := t.prompt(before)
	var mcps []ai.MCP
	if err == nil {
		mcps, err = s.MCPs(ctx, g, ids)
	}
	if err == nil {
		skills, err = s.Skills(ctx, g.Connection.OwnerID, t.Skills)
	}
	if err == nil {
		session, err = s.AI.Run(ctx, viewer(g), ai.StartInput{ServerID: t.ServerID, AccountID: account, Model: t.Model, Effort: effort, Name: t.Title, Purpose: "Tugas: " + t.Title,
			Folder: t.WorkingDirectory, Prompt: prompt, Cols: 120, Rows: 40, Task: &core.Ref{ID: t.ID, Name: t.Title}, Resume: t.Conversation,
			Approved: t.ApprovedAccountID != nil && *t.ApprovedAccountID == account, MCPs: mcps, Skills: skills})
	}
	entry := action.Entry{Kind: action.KindPrompt, Server: &core.Ref{ID: t.ServerID, Name: t.ServerName}, Content: prompt, Purpose: "Tugas: " + t.Title}
	if session != nil {
		entry.Session = &core.Ref{ID: session.ID, Name: session.Name}
	}
	s.Actions.Log(ctx, entry, err)

	changeErr := s.change(ctx, t.ListID, func(l *ListRecord, tasks []Record) error {
		delete(s.starting, t.ID)
		for i := range tasks {
			if tasks[i].ID != t.ID {
				continue
			}
			now := &tasks[i]
			switch {
			case now.Status == Running && err == nil:
			case now.Status == Running:
				s.refused(now, err)
				if err := s.Repo.SaveTask(ctx, now); err != nil {
					return err
				}
				s.notify(s.ctx, l, now) // ctx acts for the chat, which knows nothing of it
				return nil
			case session != nil: // cancelled meanwhile
				s.end(ctx, session.ID)
			}
			return s.Repo.SaveTask(ctx, now)
		}
		return nil
	})
	if changeErr != nil {
		slog.Error("Storing the start of a task failed", "task_id", t.ID, "error", changeErr)
		s.mu.Lock()
		delete(s.starting, t.ID)
		s.mu.Unlock()
	}
}

// refused decides what becomes of a task whose agent did not start.
func (s *Service) refused(t *Record, err error) {
	var known *core.APIError
	if !errors.As(err, &known) {
		slog.Error("Starting the agent of a task failed", "task_id", t.ID, "error", err)
		known = core.NewError(500, "internal_error", "Agent tidak bisa dimulai karena kesalahan di Jentera")
	}
	switch known.Code {
	case "account_logged_out", "other_account":
		t.Status, t.Error = WaitingLogin, &known.Message
		t.Attempt--
	case "account_full", "server_not_connected", ai.CodeAskFirst: // the next look asks
		t.Status = Queued
		t.Attempt--
	case "too_many_sessions":
		t.Status = Queued
		t.Attempt--
		s.later[t.ID] = time.Now().Add(noRoom)
	default:
		t.fail(known.Message)
	}
}

func (t *Record) fail(why string) {
	now := time.Now()
	t.Status, t.Error, t.EndedAt = Failed, &why, &now
}

// follow sets a running task to what its agent does. The caller stores it.
func (s *Service) follow(ctx context.Context, l *ListRecord, t *Record, g *connection.Grant, runs []ai.RunRecord) error {
	if t.Status == Checking && s.checks[t.ID] == nil && s.Servers.Connected(t.ServerID) { // see Start
		if g != nil {
			ctx = acting(ctx, l, g)
		}
		return s.check(ctx, t, g)
	}
	if t.Status != Running && t.Status != WaitingInput && t.Status != WaitingLogin {
		return nil
	}
	var r *ai.RunRecord
	if len(runs) > 0 && t.TriedAt != nil && !runs[0].StartedAt.Before(*t.TriedAt) {
		r = &runs[0]
	}
	if r == nil {
		if t.Status == WaitingLogin {
			if ready, err := s.AI.Ready(ctx, t.AccountID, t.ServerID, nil); err != nil || !ready {
				return ignoreMissing(err)
			}
		} else if t.Attempt > 0 { // Jentera ended before the agent started
			t.Attempt--
		}
		t.Status, t.Error = Queued, nil
		return nil
	}

	if g != nil {
		ctx = acting(ctx, l, g)
		ctx = core.WithVia(ctx, s.Audit.At(ctx, core.ViaFrom(ctx), r.ActivityID))
	}
	wait := func(why string) { t.Status, t.Error = WaitingInput, text(why) }
	switch {
	case r.State == ai.LoggedOut:
		t.Status, t.Error = WaitingLogin, text("Akun "+r.AccountLabel+" perlu login lagi di server "+r.ServerName)
		if ready, err := s.AI.Ready(ctx, r.AccountID, r.ServerID, &r.StateAt); err != nil || !ready {
			return ignoreMissing(err)
		}
		// The same conversation with the new login, and no other account.
		s.close(ctx, t)
		t.AccountID, t.AccountName, t.BackupAccountID, t.BackupAccountName = r.AccountID, r.AccountLabel, nil, nil
		s.again(t, runs, "")
		t.Attempt--
	case r.State == ai.Limited:
		wait("Akun " + r.AccountLabel + " kena limit provider. Tunggu sampai limitnya reset, atau batalkan lalu ulangi dengan akun lain")
	case r.State == ai.WaitingInput:
		wait("")
	case r.State == ai.Idle && r.Turns == 0:
		if time.Since(r.StateAt) > settle {
			wait("Agent tidak memulai tugasnya. Buka terminalnya")
		}
	case r.State == ai.Idle && r.Problem != nil && *r.Problem == ai.Interrupted:
		wait("Agent dihentikan sebelum selesai. Beri petunjuk di terminalnya, atau batalkan tugas ini")
	case r.State == ai.Idle && r.Problem != nil, r.State == ai.Failed:
		s.close(ctx, t)
		t.fail("Agent gagal: " + why(r))
	case r.State == ai.Idle && s.held(ctx, r):
		wait("Kamu memegang kendali terminalnya. Lepas kendali supaya tugas ini dilanjutkan")
	case r.State == ai.Idle, r.State == ai.Finished && r.Turns > 0, r.EndedAt != nil && r.Turns == 0 && r.ModelUsed == nil && r.Message == "" && r.Problem == nil && r.State == ai.Unknown:
		// shortcut: the last is a run on a PC from before Jentera could read there what an
		// agent does. Remove it when those have ended.
		t.Summary = r.Message
		s.close(ctx, t)
		return s.check(ctx, t, g)
	case r.EndedAt != nil:
		t.fail("Terminalnya berakhir sebelum agent selesai")
	case r.State == ai.Working && time.Since(r.StateAt) > time.Duration(t.MaxMinutes)*time.Minute:
		s.close(ctx, t)
		t.fail(fmt.Sprintf("Agent dihentikan karena bekerja lebih dari %d menit", t.MaxMinutes))
	default:
		t.Status, t.Error = Running, nil
	}
	return nil
}

func ignoreMissing(err error) error {
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	return err
}

func why(r *ai.RunRecord) string {
	if r.Problem != nil {
		return *r.Problem
	}
	return "programnya berhenti"
}

// held reports whether a person controls the terminal of a run.
func (s *Service) held(ctx context.Context, r *ai.RunRecord) bool {
	if r.SessionID == nil {
		return false
	}
	t, err := s.Terminals.Terminal(ctx, *r.SessionID)
	if err != nil {
		return false
	}
	row := t.Record()
	return row.Status != terminal.StatusEnded && (row.ControlLocal || row.ControlKind != nil && *row.ControlKind == terminal.ControlUser)
}

// close ends the terminals of a task, so that the account is free for the next. One that
// a person controls stays, unless a person closes it.
func (s *Service) close(ctx context.Context, t *Record) {
	runs, err := s.AI.OfTasks(ctx, []uuid.UUID{t.ID})
	if err != nil {
		slog.Error("Looking for the terminals of a task failed", "task_id", t.ID, "error", err)
		return
	}
	asked := core.Actor(ctx).ID != uuid.Nil && person(ctx)
	for i := range runs {
		if r := &runs[i]; r.EndedAt == nil && r.SessionID != nil && (asked || !s.held(ctx, r)) {
			s.end(ctx, *r.SessionID)
		}
	}
}

func (s *Service) end(ctx context.Context, session uuid.UUID) {
	ctx = context.WithoutCancel(ctx)
	core.Background.Go("Closing the terminal of a task failed", func() {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if _, err := s.Terminals.Terminate(ctx, session); err != nil && core.ErrorCode(err) != "session_ended" {
			slog.Warn("Closing the terminal of a task failed", "session_id", session, "error", err)
		}
	})
}

// check runs the command that tells whether the work is right. What the agent says of its
// own work is no proof, so without a command somebody has to look. ctx is of acting.
func (s *Service) check(ctx context.Context, t *Record, g *connection.Grant) error {
	now := time.Now()
	t.WaitingFor, t.Error, t.Checked = nil, nil, nil
	if t.CheckCommand == nil {
		t.Status, t.EndedAt = Review, &now
		return nil
	}
	if g == nil || !g.Can(connection.Terminal) || !g.Server(t.ServerID) {
		t.Status, t.EndedAt, t.Error = Review, &now, text("Pemeriksaan tidak dijalankan, karena akses koneksi ini berubah")
		return nil
	}
	t.Status = Checking
	job, err := s.Actions.Run(ctx, action.Command{ServerID: t.ServerID, Script: *t.CheckCommand, Cwd: t.WorkingDirectory, Timeout: checkFor, Purpose: "Memeriksa tugas: " + t.Title, Kind: action.KindCheck, Heavy: true})
	if err != nil {
		var known *core.APIError
		if !errors.As(err, &known) {
			return err
		}
		s.checked(t, nil, "", "Pemeriksaan tidak bisa dijalankan: "+known.Message)
		return nil
	}
	s.checks[t.ID] = job
	id, listID := t.ID, t.ListID
	core.Background.Go("Waiting for the check of a task failed", func() { s.await(id, listID, job) })
	return nil
}

// await follows the command that checks a task, and stores what comes of it.
func (s *Service) await(id, listID uuid.UUID, job *action.Job) {
	change := func(set func(t *Record)) {
		err := s.change(s.ctx, listID, func(l *ListRecord, tasks []Record) error {
			for i := range tasks {
				if t := &tasks[i]; t.ID == id && t.Status == Checking && s.checks[id] == job {
					set(t)
					if err := s.Repo.SaveTask(s.ctx, t); err != nil {
						return err
					}
					if t.Status != Checking {
						s.notify(s.ctx, l, t)
					}
					return nil
				}
			}
			return nil
		})
		if err != nil {
			slog.Error("Storing the check of a task failed", "task_id", id, "error", err)
		}
	}
	select {
	case <-job.Begun:
	case <-job.Done:
	case <-s.ctx.Done():
	case <-time.After(noTurn):
		change(func(t *Record) { t.WaitingFor = text(ForHeavy) })
		select {
		case <-job.Begun:
			change(func(t *Record) { t.WaitingFor = nil })
		case <-job.Done:
		case <-s.ctx.Done():
		}
	}
	select {
	case <-job.Done:
	case <-s.ctx.Done(): // the next start goes on, or says that it is not certain
		return
	}
	change(func(t *Record) { s.result(t, job) })
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.checks[id] == job {
		delete(s.checks, id)
	}
}

func (s *Service) result(t *Record, job *action.Job) {
	r := job.Result(4 * keepOutput)
	output := last(strings.TrimSpace(strings.TrimSpace(r.Stdout)+"\n"+strings.TrimSpace(r.Stderr)), keepOutput)
	switch a := r.Action; {
	case a.Status == action.StatusSuccess:
		s.checked(t, a.ExitCode, output, "")
	case a.Status == action.StatusTimedOut:
		s.checked(t, nil, output, fmt.Sprintf("Pemeriksaan dihentikan setelah %d menit", int(checkFor.Minutes())))
	case a.ExitCode != nil:
		s.checked(t, a.ExitCode, output, fmt.Sprintf("Pemeriksaan gagal dengan kode %d", *a.ExitCode))
	case a.Status == action.StatusInterrupted:
		s.checked(t, nil, output, "Pemeriksaan dihentikan")
	case a.Status == action.StatusFailed: // without an exit code it did not begin
		s.checked(t, nil, "", "Pemeriksaan tidak bisa dijalankan: "+output)
	default:
		s.checked(t, nil, output, "Hasil pemeriksaan tidak pasti")
	}
}

// checked stores the result of a check: failed when why is set.
func (s *Service) checked(t *Record, code *int, output, why string) {
	now := time.Now()
	t.Status, t.WaitingFor, t.Error, t.EndedAt, t.Checked = Done, nil, nil, &now, &Check{ExitCode: code, Output: output, At: now}
	if why != "" {
		t.fail(why)
	}
}

// last returns the last max characters of a text that a program wrote.
func last(s string, max int) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "\uFFFD")
	if n := utf8.RuneCountInString(s); n > max {
		return "…" + string([]rune(s)[n-max+1:])
	}
	return s
}
