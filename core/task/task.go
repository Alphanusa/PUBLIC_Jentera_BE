package task

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/action"
	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/core/terminal"
)

const (
	// MaxTasks and MaxParallel are per list.
	MaxTasks    = 50
	MaxParallel = 10
	// MaxMinutes is how long an agent may work at a time.
	MaxMinutes     = 24 * 60
	DefaultMinutes = 120
	// maxRetries is how often an AI may try a task again. After that a person decides.
	maxRetries = 2
)

// Deps are the parts of Jentera that tasks need.
type Deps struct {
	Repo        Repository
	AI          *ai.Service
	Terminals   *terminal.Service
	Servers     *server.Service
	Actions     *action.Service
	Connections *connection.Service
	Emergency   *emergency.Service
	Audit       *audit.Service
	Events      *core.Events
	// Notify tells the owner of a list about a task that needs somebody, or that the
	// whole list is done, when t is nil.
	Notify func(ctx context.Context, ownerID uuid.UUID, l *ListRecord, t *Record)
	// MCPs returns the MCP servers of the hub for an agent, if the connection may use them.
	MCPs func(ctx context.Context, g *connection.Grant, ids []uuid.UUID) ([]ai.MCP, error)
	// Skills returns the skills of the owner for an agent whose leader chose some.
	Skills func(ctx context.Context, owner uuid.UUID, chosen []string) ([]ai.Skill, error)
}

// Service runs the tasks.
type Service struct {
	Deps
	ctx  context.Context // of the process
	kick chan struct{}

	// mu is held by whoever changes a list or task, so that nobody writes over the
	// change of another.
	mu       sync.Mutex
	starting map[uuid.UUID]uuid.UUID   // the account of tasks whose agent starts now
	later    map[uuid.UUID]time.Time   // when to try a task again that a server had no room for
	checks   map[uuid.UUID]*action.Job // the commands that check tasks now
	changed  chan struct{}             // closed at every change
}

func New(deps Deps) *Service {
	return &Service{Deps: deps, ctx: context.Background(), kick: make(chan struct{}, 1), starting: map[uuid.UUID]uuid.UUID{}, later: map[uuid.UUID]time.Time{}, checks: map[uuid.UUID]*action.Job{}, changed: make(chan struct{})}
}

// Task is a task as the API shows it.
type Task struct {
	ID               uuid.UUID   `json:"id"`
	ListID           uuid.UUID   `json:"list_id"`
	Title            string      `json:"title"`
	Instructions     string      `json:"instructions"`
	InstructionsFile *string     `json:"instructions_file"`
	Criteria         string      `json:"criteria"`
	CheckCommand     *string     `json:"check_command"`
	Server           core.Ref    `json:"server"`
	WorkingDirectory string      `json:"working_directory"`
	Branch           *string     `json:"branch"`
	Provider         string      `json:"provider"`
	Account          core.Ref    `json:"account"`
	AccountReason    string      `json:"account_reason"`
	BackupAccount    *core.Ref   `json:"backup_account"`
	Model            string      `json:"model"`
	ModelUsed        *string     `json:"model_used"`
	ModelReason      string      `json:"model_reason"`
	Effort           *string     `json:"effort"`
	MCPs             []core.Ref  `json:"mcps"`
	Skills           []string    `json:"skills"`
	MaxMinutes       int         `json:"max_minutes"`
	DependsOn        []uuid.UUID `json:"depends_on"`
	Status           string      `json:"status"`
	WaitingFor       *string     `json:"waiting_for"`
	Attempt          int         `json:"attempt"`
	Session          *core.Ref   `json:"session"`
	Summary          string      `json:"summary"`
	Links            []string    `json:"links"`
	Results          []ai.Result `json:"results"`
	Error            *string     `json:"error"`
	Check            *Check      `json:"check"`
	Usage            *ai.Usage   `json:"usage"`
	Position         int         `json:"position"`
	StartedAt        *time.Time  `json:"started_at"`
	EndedAt          *time.Time  `json:"ended_at"`
	CreatedAt        time.Time   `json:"created_at"`
}

// List is a list as the API shows it.
type List struct {
	ID          uuid.UUID  `json:"id"`
	Title       string     `json:"title"`
	Status      string     `json:"status"`
	MaxParallel int        `json:"max_parallel"`
	Connection  core.Ref   `json:"connection"`
	Chat        core.Ref   `json:"chat"`
	Project     *core.Ref  `json:"project"`
	Tasks       []*Task    `json:"tasks"`
	Usage       *ai.Usage  `json:"usage"`
	CreatedAt   time.Time  `json:"created_at"`
	EndedAt     *time.Time `json:"ended_at"`
	Revision    int64      `json:"-"`
}

// ofTask returns the runs of a task, the newest first.
func ofTask(runs []ai.RunRecord, id uuid.UUID) []ai.RunRecord {
	var own []ai.RunRecord
	for _, r := range runs {
		if r.TaskID != nil && *r.TaskID == id {
			own = append(own, r)
		}
	}
	return own
}

func all(*ai.RunRecord) bool { return true }

func view(t *Record, runs []ai.RunRecord) *Task {
	v := &Task{ID: t.ID, ListID: t.ListID, Title: t.Title, Instructions: t.Instructions, InstructionsFile: t.InstructionsFile, Criteria: t.Criteria,
		CheckCommand: t.CheckCommand, Server: core.Ref{ID: t.ServerID, Name: t.ServerName}, WorkingDirectory: t.WorkingDirectory, Branch: t.Branch,
		Provider: t.Provider, Account: core.Ref{ID: t.AccountID, Name: t.AccountName}, AccountReason: t.AccountReason,
		BackupAccount: core.RefOf(t.BackupAccountID, t.BackupAccountName), Model: t.Model, ModelReason: t.ModelReason, Effort: t.Effort, MCPs: t.MCPs, Skills: t.Skills, MaxMinutes: t.MaxMinutes,
		DependsOn: t.DependsOn, Status: t.Status, WaitingFor: t.WaitingFor, Attempt: t.Attempt, Summary: t.Summary, Links: t.Links, Results: ai.Results(runs), Error: t.Error,
		Check: t.Checked, Usage: ai.Sum(runs, all), Position: t.Position, StartedAt: t.StartedAt, EndedAt: t.EndedAt, CreatedAt: t.CreatedAt}
	if len(runs) == 0 {
		return v
	}
	last := &runs[0]
	v.ModelUsed = last.ModelUsed
	v.Session = core.RefOf(last.SessionID, &last.SessionName)
	if t.Status != Queued { // the backup, maybe
		v.Account = core.Ref{ID: last.AccountID, Name: last.AccountLabel}
	}
	return v
}

// Views returns lists as the API shows them.
func (s *Service) Views(ctx context.Context, rows []ListRecord) ([]*List, error) {
	ids := make([]uuid.UUID, len(rows))
	for i := range rows {
		ids[i] = rows[i].ID
	}
	tasks, err := s.Repo.Tasks(ctx, ids)
	if err != nil {
		return nil, err
	}
	ids = make([]uuid.UUID, len(tasks))
	for i := range tasks {
		ids[i] = tasks[i].ID
	}
	runs, err := s.AI.OfTasks(ctx, ids)
	if err != nil {
		return nil, err
	}
	views := make([]*List, len(rows))
	for i := range rows {
		l := &rows[i]
		v := &List{ID: l.ID, Title: l.Title, Status: l.Status, MaxParallel: l.MaxParallel, Connection: core.Ref{ID: l.ConnectionID, Name: l.ConnectionLabel},
			Chat: core.Ref{ID: l.ChatID, Name: l.ChatLabel}, Project: core.RefOf(l.ProjectID, l.ProjectName), Tasks: []*Task{}, CreatedAt: l.CreatedAt, EndedAt: l.EndedAt, Revision: l.Revision}
		var used []ai.RunRecord
		for j := range tasks {
			if tasks[j].ListID == l.ID {
				own := ofTask(runs, tasks[j].ID)
				v.Tasks, used = append(v.Tasks, view(&tasks[j], own)), append(used, own...)
			}
		}
		v.Usage = ai.Sum(used, all)
		views[i] = v
	}
	return views, nil
}

// List returns one list.
func (s *Service) List(ctx context.Context, id uuid.UUID) (*List, error) {
	row, err := s.Repo.List(ctx, id)
	if err != nil {
		return nil, err
	}
	views, err := s.Views(ctx, []ListRecord{*row})
	if err != nil {
		return nil, err
	}
	return views[0], nil
}

// Task returns one task with its runs, the newest first.
func (s *Service) Task(ctx context.Context, id uuid.UUID) (*Task, []ai.RunRecord, error) {
	row, err := s.Repo.Task(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	runs, err := s.AI.OfTasks(ctx, []uuid.UUID{id})
	if err != nil {
		return nil, nil, err
	}
	return view(row, runs), runs, nil
}

// Wait returns a list once it changed after revision, or when ctx ends.
func (s *Service) Wait(ctx context.Context, id uuid.UUID, revision int64) (*List, error) {
	for {
		s.mu.Lock()
		changed := s.changed
		s.mu.Unlock()
		l, err := s.List(context.WithoutCancel(ctx), id)
		if err != nil || l.Revision > revision || l.EndedAt != nil {
			return l, err
		}
		select {
		case <-changed:
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return l, nil
			}
			return l, ctx.Err()
		}
	}
}

// Input is a new task. DependsOn has the places of earlier tasks in the same list.
type Input struct {
	Title            string
	Instructions     string
	InstructionsFile string
	Criteria         string
	CheckCommand     string
	ServerID         uuid.UUID
	WorkingDirectory string
	Branch           string
	AccountID        uuid.UUID
	AccountReason    string
	BackupAccountID  *uuid.UUID
	Model            string
	ModelReason      string
	Effort           string
	MCPs             []uuid.UUID
	Skills           []string
	MaxMinutes       int
	DependsOn        []int
}

func text(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// allowed checks what a connection chose, or whether it still may. The path has its
// plain form afterwards.
func (s *Service) allowed(ctx context.Context, g *connection.Grant, t *Record, accountID uuid.UUID) (*ai.AccountRecord, error) {
	if err := g.Active(); err != nil {
		return nil, err
	}
	if err := g.Need(connection.Agent); err != nil {
		return nil, err
	}
	if !g.Server(t.ServerID) {
		return nil, connection.ErrServer
	}
	project, err := s.Servers.ProjectFolder(ctx, t.ServerID)
	if err != nil {
		return nil, err
	}
	folder, err := g.Path(t.WorkingDirectory, project)
	if err != nil {
		return nil, err
	}
	t.WorkingDirectory = folder
	if !g.Account(accountID) {
		return nil, errAccount
	}
	effort := ""
	if t.Effort != nil {
		effort = *t.Effort
	}
	return s.AI.Usable(ctx, viewer(g), t.ServerID, accountID, t.Model, effort)
}

var errAccount = core.NewError(http.StatusForbidden, "account_not_allowed", "Koneksi ini tidak boleh memakai akun AI itu")

func viewer(g *connection.Grant) ai.Viewer {
	return ai.Viewer{ID: g.Connection.OwnerID, Permissions: g.Owner}
}

// Create stores a list for the chat in ctx and starts what does not wait. A repeated call
// with the same key returns the list of the first.
func (s *Service) Create(ctx context.Context, g *connection.Grant, key, title string, parallel int, inputs []Input) (*List, error) {
	if key != "" {
		if l, err := s.Repo.ByKey(ctx, g.Connection.ID, key); err == nil {
			return s.List(ctx, l.ID)
		} else if !errors.Is(err, core.ErrNotFound) {
			return nil, err
		}
	}
	now := time.Now()
	via := core.ViaFrom(ctx)
	l := &ListRecord{ID: core.NewID(), ConnectionID: g.Connection.ID, ChatID: via.Chat.ID, ActivityID: via.Activity, IdempotencyKey: text(key), Title: title, Status: Active, MaxParallel: parallel, Revision: 1, CreatedAt: now}
	tasks := make([]Record, len(inputs))
	for i, in := range inputs {
		t := Record{ID: core.NewID(), ListID: l.ID, Position: i + 1, Title: in.Title, Instructions: in.Instructions, InstructionsFile: text(in.InstructionsFile), Criteria: in.Criteria,
			CheckCommand: text(in.CheckCommand), ServerID: in.ServerID, WorkingDirectory: in.WorkingDirectory, Branch: text(in.Branch), AccountID: in.AccountID,
			AccountReason: in.AccountReason, Model: in.Model, ModelReason: in.ModelReason, Effort: text(in.Effort), MaxMinutes: in.MaxMinutes,
			MCPs: []core.Ref{}, Skills: append([]string{}, in.Skills...), DependsOn: []uuid.UUID{}, Status: Queued, Links: []string{}, CreatedAt: now}
		for _, place := range in.DependsOn {
			t.DependsOn = append(t.DependsOn, tasks[place].ID)
		}
		account, err := s.allowed(ctx, g, &t, in.AccountID)
		if err != nil {
			return nil, inTask(i, err)
		}
		t.Provider, t.AccountName = account.Provider, account.Label
		if in.BackupAccountID != nil {
			backup, err := s.allowed(ctx, g, &t, *in.BackupAccountID)
			if err != nil {
				return nil, inTask(i, err)
			}
			if backup.Provider != account.Provider || backup.ID == account.ID {
				return nil, inTask(i, core.NewError(http.StatusBadRequest, "bad_backup_account", "Akun cadangan harus akun lain dari provider yang sama"))
			}
			t.BackupAccountID, t.BackupAccountName = &backup.ID, &backup.Label
		}
		mcps, err := s.MCPs(ctx, g, in.MCPs)
		if err != nil {
			return nil, inTask(i, err)
		}
		for _, m := range mcps {
			t.MCPs = append(t.MCPs, m.Ref)
		}
		if t.ServerName, err = s.Servers.Name(ctx, t.ServerID); err != nil {
			return nil, err
		}
		tasks[i] = t
	}
	if err := s.Repo.Create(ctx, l, tasks); errors.Is(err, core.ErrDuplicate) {
		first, err := s.Repo.ByKey(ctx, g.Connection.ID, key)
		if err != nil {
			return nil, err
		}
		return s.List(ctx, first.ID)
	} else if err != nil {
		return nil, err
	}
	s.record(ctx, "task_list.create", l, nil, map[string]any{"tasks": len(tasks)})
	s.mu.Lock()
	s.publish(ctx, l, tasks)
	s.mu.Unlock()
	s.Kick()
	return s.List(ctx, l.ID)
}

// inTask names the task that an error is about.
func inTask(i int, err error) error {
	var known *core.APIError
	if !errors.As(err, &known) {
		return err
	}
	with := *known
	with.Message = fmt.Sprintf("Task %d: %s", i+1, with.Message)
	return &with
}

func (s *Service) record(ctx context.Context, action string, l *ListRecord, t *Record, details map[string]any) {
	entry := audit.Entry{Action: action, Details: map[string]any{"task_list": core.Ref{ID: l.ID, Name: l.Title}}}
	if t != nil {
		entry.Details["task"] = core.Ref{ID: t.ID, Name: t.Title}
		entry.Server = core.Ref{ID: t.ServerID, Name: t.ServerName}
	}
	for k, v := range details {
		entry.Details[k] = v
	}
	s.Audit.Record(ctx, entry)
}

// publish tells everybody that a list changed. The caller holds mu.
func (s *Service) publish(ctx context.Context, l *ListRecord, tasks []Record) {
	close(s.changed)
	s.changed = make(chan struct{})
	ctx = context.WithoutCancel(ctx)
	v, err := s.List(ctx, l.ID)
	if err != nil {
		slog.Error("Reading a changed task list failed", "task_list_id", l.ID, "error", err)
		return
	}
	s.Events.Publish(core.Event{Type: "task_list.updated", Permission: permission.SessionRead, Data: v})
	var accounts []uuid.UUID
	for i := range tasks { // their number of queued tasks may have changed
		if !slices.Contains(accounts, tasks[i].AccountID) {
			accounts = append(accounts, tasks[i].AccountID)
			s.AI.Changed(ctx, tasks[i].AccountID)
		}
	}
}

// change does f with a list, stores the list, and tells everybody. f stores the tasks.
func (s *Service) change(ctx context.Context, id uuid.UUID, f func(l *ListRecord, tasks []Record) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.Repo.List(ctx, id)
	if err != nil {
		return err
	}
	tasks, err := s.Repo.Tasks(ctx, []uuid.UUID{id})
	if err != nil {
		return err
	}
	if err := f(l, tasks); err != nil {
		return err
	}
	if err := s.save(ctx, l, tasks); err != nil {
		return err
	}
	s.Kick()
	return nil
}

// save stores a changed list with the status that its tasks give it.
func (s *Service) save(ctx context.Context, l *ListRecord, tasks []Record) error {
	open, finished := slices.ContainsFunc(tasks, func(t Record) bool { return t.Status != Done && t.Status != Cancelled }), false
	switch now := time.Now(); {
	case open:
		l.EndedAt = nil
		if l.Status == Done || l.Status == Cancelled { // a task is tried again
			l.Status = Active
		}
	case l.EndedAt == nil:
		l.EndedAt = &now
		if l.Status != Cancelled {
			l.Status, finished = Done, true
		}
	}
	l.Revision++
	if err := s.Repo.SaveList(ctx, l); err != nil {
		return err
	}
	s.publish(ctx, l, tasks)
	if finished {
		s.notify(ctx, l, nil)
	}
	return nil
}

var errFinished = core.Conflict("task_list_finished", "Daftar tugas ini sudah selesai")

// Pause lets the running tasks end and starts no others.
func (s *Service) Pause(ctx context.Context, id uuid.UUID) (*List, error) {
	err := s.change(ctx, id, func(l *ListRecord, _ []Record) error {
		if l.EndedAt != nil {
			return errFinished
		}
		// An AI cannot turn the pause of a person into its own.
		l.Held = l.Status == Paused && l.Held || core.ViaFrom(ctx).Connection.ID == uuid.Nil
		l.Status = Paused
		s.record(ctx, "task_list.pause", l, nil, nil)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.List(ctx, id)
}

// Resume goes on with a paused list. An AI may only do that when it paused the list itself.
func (s *Service) Resume(ctx context.Context, id uuid.UUID) (*List, error) {
	err := s.change(ctx, id, func(l *ListRecord, _ []Record) error {
		if l.EndedAt != nil {
			return errFinished
		}
		if l.Held && core.ViaFrom(ctx).Connection.ID != uuid.Nil {
			return core.Conflict("paused_by_user", "Daftar ini dijeda user, stop darurat, atau karena koneksinya diputus. Hanya user yang bisa melanjutkannya")
		}
		l.Status, l.Held = Active, false
		s.record(ctx, "task_list.resume", l, nil, nil)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.List(ctx, id)
}

// Change changes the order of all tasks of a list, or how many may run at once.
func (s *Service) Change(ctx context.Context, id uuid.UUID, order []uuid.UUID, parallel *int) (*List, error) {
	err := s.change(ctx, id, func(l *ListRecord, tasks []Record) error {
		if l.EndedAt != nil {
			return errFinished
		}
		if parallel != nil {
			l.MaxParallel = *parallel
		}
		s.record(ctx, "task_list.update", l, nil, map[string]any{"max_parallel": l.MaxParallel, "order": order != nil})
		if order == nil {
			return nil
		}
		if len(order) != len(tasks) {
			return errOrder
		}
		for i := range tasks {
			at := slices.Index(order, tasks[i].ID)
			if at < 0 {
				return errOrder
			}
			tasks[i].Position = at + 1
		}
		for i := range tasks {
			if err := s.Repo.SaveTask(ctx, &tasks[i]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.List(ctx, id)
}

var errOrder = core.NewError(http.StatusBadRequest, "bad_order", "Urutan harus berisi semua tugas di daftar itu, masing-masing sekali")

// person reports whether a person acts, not an AI.
func person(ctx context.Context) bool { return core.ViaFrom(ctx).Connection.ID == uuid.Nil }

func (s *Service) cancel(ctx context.Context, t *Record) error {
	now := time.Now()
	t.Status, t.WaitingFor, t.EndedAt = Cancelled, nil, &now
	if job := s.checks[t.ID]; job != nil {
		job.Stop()
	}
	if err := s.unask(ctx, t); err != nil {
		return err
	}
	s.close(ctx, t)
	return s.Repo.SaveTask(ctx, t)
}

// Cancel ends tasks of a list that are not over, or all of them without ids.
func (s *Service) Cancel(ctx context.Context, listID uuid.UUID, ids []uuid.UUID) (*List, error) {
	err := s.change(ctx, listID, func(l *ListRecord, tasks []Record) error {
		if l.EndedAt != nil {
			return errFinished
		}
		for _, id := range ids {
			if !slices.ContainsFunc(tasks, func(t Record) bool { return t.ID == id }) {
				return core.ErrNotFound
			}
		}
		for i := range tasks {
			t := &tasks[i]
			if t.Status == Done || t.Status == Cancelled || ids != nil && !slices.Contains(ids, t.ID) {
				continue
			}
			if err := s.cancel(ctx, t); err != nil {
				return err
			}
			if ids != nil {
				s.record(ctx, "task.cancel", l, t, nil)
			}
		}
		if ids == nil {
			l.Status = Cancelled
			s.record(ctx, "task_list.cancel", l, nil, nil)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.List(ctx, listID)
}

// changeTask does f with one task and stores it.
func (s *Service) changeTask(ctx context.Context, id uuid.UUID, f func(l *ListRecord, t *Record) error) (*Task, error) {
	row, err := s.Repo.Task(ctx, id)
	if err != nil {
		return nil, err
	}
	err = s.change(ctx, row.ListID, func(l *ListRecord, tasks []Record) error {
		for i := range tasks {
			if tasks[i].ID == id {
				was := tasks[i].Status
				if err := f(l, &tasks[i]); err != nil {
					return err
				}
				if err := s.Repo.SaveTask(ctx, &tasks[i]); err != nil {
					return err
				}
				if tasks[i].Status != was {
					s.notify(ctx, l, &tasks[i])
				}
				return nil
			}
		}
		return core.ErrNotFound
	})
	if err != nil {
		return nil, err
	}
	v, _, err := s.Task(ctx, id)
	return v, err
}

// CancelTask ends one task.
func (s *Service) CancelTask(ctx context.Context, id uuid.UUID) (*Task, error) {
	return s.changeTask(ctx, id, func(l *ListRecord, t *Record) error {
		if t.Status == Done || t.Status == Cancelled {
			return core.Conflict("task_finished", "Tugas ini sudah selesai")
		}
		s.record(ctx, "task.cancel", l, t, nil)
		return s.cancel(ctx, t)
	})
}

// Update is what somebody found out about a task.
type Update struct {
	Passed  *bool  // the result of looking at it
	Note    string // what was wrong, or what the result is
	Links   []string
	Summary *string
}

// Update stores the result of a review, or a better summary and links.
func (s *Service) Update(ctx context.Context, id uuid.UUID, u Update) (*Task, error) {
	return s.changeTask(ctx, id, func(l *ListRecord, t *Record) error {
		if u.Summary != nil {
			t.Summary = *u.Summary
		}
		if u.Links != nil {
			t.Links = u.Links
		}
		if u.Passed == nil {
			return nil
		}
		if t.Status != Review && t.Status != Failed {
			return core.Conflict("not_reviewable", "Hasil hanya bisa dinyatakan untuk tugas yang menunggu pemeriksaan atau gagal")
		}
		now := time.Now()
		t.Status, t.Error, t.EndedAt = Done, nil, &now
		if *u.Passed && u.Note != "" {
			t.Summary = u.Note
		}
		if !*u.Passed {
			note := u.Note
			if note == "" {
				note = "Dinyatakan gagal setelah diperiksa"
			}
			t.Status, t.Error = Failed, &note
		}
		s.record(ctx, "task.review", l, t, map[string]any{"passed": *u.Passed})
		return nil
	})
}

// Again is how to try a task again. What is not set stays the same.
type Again struct {
	AccountID *uuid.UUID
	Model     *string
	Effort    *string // "" for the choice of the model
	Note      string
	By        *ai.Viewer // a person, who must be allowed to use the account too
}

// Retry puts a task that failed back in the queue.
func (s *Service) Retry(ctx context.Context, id uuid.UUID, again Again) (*Task, error) {
	return s.changeTask(ctx, id, func(l *ListRecord, t *Record) error {
		if t.Status != Failed && t.Status != Cancelled && t.Status != Review {
			return core.Conflict("not_retryable", "Hanya tugas yang gagal, dibatalkan, atau menunggu pemeriksaan yang bisa diulangi")
		}
		if !person(ctx) {
			if t.AIRetries >= maxRetries {
				return core.Conflict("too_many_retries", "AI sudah dua kali mengulangi tugas ini. Selanjutnya user yang memutuskan")
			}
			t.AIRetries++
		}
		runs, err := s.AI.OfTasks(ctx, []uuid.UUID{id})
		if err != nil {
			return err
		}
		if again.Model != nil {
			t.Model = *again.Model
		}
		if again.Effort != nil {
			t.Effort = text(*again.Effort)
		}
		account := t.AccountID
		if again.AccountID != nil {
			account = *again.AccountID
		}
		g, err := s.Connections.Look(ctx, l.ConnectionID)
		if errors.Is(err, core.ErrNotFound) {
			return core.Conflict("connection_ended", "Koneksi AI yang membuat tugas ini sudah diputus")
		}
		if err != nil {
			return err
		}
		chosen, err := s.allowed(ctx, g, t, account)
		if err != nil {
			return err
		}
		if again.By != nil {
			effort := ""
			if t.Effort != nil {
				effort = *t.Effort
			}
			if _, err := s.AI.Usable(ctx, *again.By, t.ServerID, account, t.Model, effort); err != nil {
				return err
			}
		}
		if chosen.Provider != t.Provider || t.BackupAccountID != nil && *t.BackupAccountID == account {
			t.BackupAccountID, t.BackupAccountName = nil, nil
		}
		t.Provider, t.AccountID, t.AccountName = chosen.Provider, chosen.ID, chosen.Label
		if err := s.unask(ctx, t); err != nil {
			return err
		}
		// A person who tries it again says yes with that. An AI has to ask once more.
		t.ApprovedAccountID = nil
		if person(ctx) {
			t.ApprovedAccountID = &chosen.ID
		}
		s.again(t, runs, again.Note)
		s.record(ctx, "task.retry", l, t, map[string]any{"account_id": t.AccountID, "model": t.Model})
		return nil
	})
}

// again makes a task wait for its next attempt, which goes on with the conversation of
// the last one when that was with the same account.
func (s *Service) again(t *Record, runs []ai.RunRecord, note string) {
	t.Conversation = ""
	if len(runs) > 0 && runs[0].AccountID == t.AccountID {
		t.Conversation = runs[0].Conversation
	}
	parts := []string{}
	if note = strings.TrimSpace(note); note != "" {
		parts = append(parts, note)
	}
	if t.Checked != nil && (t.Checked.ExitCode == nil || *t.Checked.ExitCode != 0) && t.CheckCommand != nil {
		parts = append(parts, "Pemeriksaan `"+*t.CheckCommand+"` gagal:\n"+t.Checked.Output)
	}
	t.Note = strings.Join(parts, "\n\n")
	t.Status, t.WaitingFor, t.Error, t.Checked, t.EndedAt = Queued, nil, nil, nil, nil
	t.TriedAt = nil // the runs so far say nothing of the next attempt
	delete(s.later, t.ID)
}

// Handover gives a list to the chat in ctx, which goes on with it in place of the chat that
// made it. Both are of the same connection.
func (s *Service) Handover(ctx context.Context, id uuid.UUID) error {
	s.mu.Lock() // so that no agent starts for the chat before
	defer s.mu.Unlock()
	l, err := s.Repo.List(ctx, id)
	if err != nil {
		return err
	}
	via := core.ViaFrom(ctx)
	if err := s.Repo.Hand(ctx, id, via.Chat.ID, via.Activity); err != nil {
		return err
	}
	s.record(ctx, "task_list.handover", l, nil, map[string]any{"from": l.ChatLabel, "to": via.Chat})
	s.publish(ctx, l, nil)
	return nil
}

// ConnectionEnded pauses the lists of a connection that was ended.
func (s *Service) ConnectionEnded(ctx context.Context, id uuid.UUID) {
	if err := s.hold(ctx, func(l *ListRecord) bool { return l.ConnectionID == id }); err != nil {
		slog.Error("Pausing the tasks of a connection failed", "connection_id", id, "error", err)
	}
}

// Halt implements emergency.Halter: no list goes on by itself afterwards.
func (s *Service) Halt(ctx context.Context) error {
	return s.hold(ctx, func(*ListRecord) bool { return true })
}

// Halted implements emergency.Halter. The sessions of the tasks are those of the terminals.
func (s *Service) Halted(context.Context) []emergency.Item { return nil }

var _ emergency.Halter = (*Service)(nil)

func (s *Service) hold(ctx context.Context, which func(*ListRecord) bool) error {
	lists, err := s.Repo.Open(ctx)
	if err != nil {
		return err
	}
	for i := range lists {
		if !which(&lists[i]) {
			continue
		}
		err := s.change(ctx, lists[i].ID, func(l *ListRecord, _ []Record) error {
			l.Status, l.Held = Paused, true
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}
