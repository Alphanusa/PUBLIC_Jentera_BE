package mcp

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/action"
	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/task"
	"github.com/alphanusa/public_jentera_be/core/terminal"
)

// taskView is a task in a list, without what the model wrote itself.
type taskView struct {
	ID         uuid.UUID   `json:"task_id"`
	Title      string      `json:"title"`
	Status     string      `json:"status"`
	WaitingFor *string     `json:"waiting_for,omitempty"`
	Account    core.Ref    `json:"account"`
	Model      string      `json:"model"`
	DependsOn  []uuid.UUID `json:"depends_on,omitempty"`
	Attempt    int         `json:"attempt"`
	SessionID  *uuid.UUID  `json:"session_id,omitempty"`
	Summary    string      `json:"summary,omitempty"` // the beginning
	Results    []ai.Result `json:"results,omitempty"`
	Error      *string     `json:"error,omitempty"`
}

type listView struct {
	ID       uuid.UUID  `json:"task_list_id"`
	Title    string     `json:"title"`
	Status   string     `json:"status"`
	Chat     string     `json:"chat"`
	Project  *string    `json:"project,omitempty"`
	Revision int64      `json:"revision"`
	Tasks    []taskView `json:"tasks"`
	Usage    *ai.Usage  `json:"usage"`
}

func viewList(l *task.List) listView {
	v := listView{ID: l.ID, Title: l.Title, Status: l.Status, Chat: l.Chat.Name, Revision: l.Revision, Tasks: []taskView{}, Usage: l.Usage}
	if l.Project != nil {
		v.Project = &l.Project.Name
	}
	for _, t := range l.Tasks {
		one := taskView{ID: t.ID, Title: t.Title, Status: t.Status, WaitingFor: t.WaitingFor, Account: t.Account, Model: t.Model, DependsOn: t.DependsOn, Attempt: t.Attempt,
			Summary: action.Cut(t.Summary, 200), Results: t.Results, Error: t.Error}
		if t.Session != nil {
			one.SessionID = &t.Session.ID
		}
		v.Tasks = append(v.Tasks, one)
	}
	return v
}

// attempt is one agent that worked on a task.
type attempt struct {
	SessionID   *uuid.UUID `json:"session_id"`
	Account     core.Ref   `json:"account"`
	Model       string     `json:"model"`
	ModelUsed   *string    `json:"model_used"`
	Effort      *string    `json:"effort"`
	AgentState  string     `json:"agent_state"`
	Problem     *string    `json:"problem,omitempty"`
	LastMessage string     `json:"last_message,omitempty"`
	Usage       *ai.Usage  `json:"usage"`
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at"`
}

// lists returns the task lists that the connection may see.
func (s *Server) lists(ctx context.Context, c *call, filter task.Filter, limit int) ([]listView, error) {
	given, err := s.Connections.GrantedIDs(ctx, c.Grant, connection.KindTaskList)
	if err != nil {
		return nil, err
	}
	filter.ConnectionID, filter.IDs = c.Connection.ID, given
	rows, err := s.Tasks.Repo.Lists(ctx, filter, limit)
	if err != nil {
		return nil, err
	}
	lists, err := s.Tasks.Views(ctx, rows)
	views := []listView{}
	for _, l := range lists {
		views = append(views, viewList(l))
	}
	return views, err
}

// list returns the id of a list that the connection may see, or only its own.
func (s *Server) list(ctx context.Context, c *call, field, text string, own bool) (uuid.UUID, error) {
	id, err := parseID(field, text)
	if err != nil {
		return id, err
	}
	return id, s.sees(ctx, c, id, own)
}

func (s *Server) sees(ctx context.Context, c *call, listID uuid.UUID, own bool) error {
	l, err := s.Tasks.Repo.List(ctx, listID)
	if errors.Is(err, core.ErrNotFound) {
		return connection.ErrObject
	}
	if err != nil || l.ConnectionID == c.Connection.ID {
		return err
	}
	given, err := s.Connections.Granted(ctx, c.Grant, connection.KindTaskList, listID)
	if err != nil {
		return err
	}
	if !given {
		return connection.ErrObject
	}
	if own {
		return core.Conflict("other_connection", "This task list belongs to another connection. You may read it, not change it")
	}
	return nil
}

func (s *Server) task(ctx context.Context, c *call, text string, own bool) (*task.Record, error) {
	id, err := parseID("task_id", text)
	if err != nil {
		return nil, err
	}
	t, err := s.Tasks.Repo.Task(ctx, id)
	if errors.Is(err, core.ErrNotFound) {
		return nil, connection.ErrObject
	}
	if err != nil {
		return nil, err
	}
	return t, s.sees(ctx, c, t.ListID, own)
}

func (s *Server) addTasks() {
	add(s, tool{name: "create_tasks", title: "Create tasks", about: "Divides work into tasks, each done by a new Codex or Claude Code. Jentera starts a task when those in its depends_on are done, also after this chat has ended. " +
		"Make tasks small: one clear result that can be checked, and no two that change the same files at the same time. Tasks that change code in parallel need a git worktree and branch each; make those first with exec_command. " +
		"You choose the account and model for every task from list_ai_accounts and list_models; Jentera never replaces them. A task with an account that has ask_first waits until the user allows it; Jentera asks them. With check_command a task is done when that command succeeds. Without one it waits for your record_task_update, and so do the tasks after it. An agent also gets the results, such as commits and files, that the agents of the tasks in its depends_on listed.", destroys: true},
		func(ctx context.Context, c *call, in struct {
			controller
			IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"any unique text; a repeated call with the same key returns the first list"`
			Title          string `json:"title" jsonschema:"what the tasks are for together, for the user"`
			MaxParallel    int    `json:"max_parallel,omitempty" jsonschema:"how many may run at once, 1 to 10; default 3"`
			Tasks          []struct {
				Key              string   `json:"key,omitempty" jsonschema:"short name for depends_on of later tasks"`
				Title            string   `json:"title"`
				Instructions     string   `json:"instructions,omitempty" jsonschema:"complete: the agent knows nothing of this chat. This or instructions_file is needed"`
				InstructionsFile string   `json:"instructions_file,omitempty" jsonschema:"path of a file on the server with the instructions"`
				Criteria         string   `json:"criteria,omitempty" jsonschema:"when the task is done; the agent reads it too"`
				CheckCommand     string   `json:"check_command,omitempty" jsonschema:"command that Jentera runs in working_directory when the agent has finished; exit code 0 means that the task is done"`
				ServerID         string   `json:"server_id"`
				WorkingDirectory string   `json:"working_directory,omitempty" jsonschema:"full path of an existing folder; empty is the work folder of this chat, which Jentera makes"`
				Branch           string   `json:"branch,omitempty" jsonschema:"git branch of the folder, for the user"`
				AccountID        string   `json:"account_id,omitempty" jsonschema:"needed; from list_ai_accounts; also decides between Codex and Claude Code"`
				AccountReason    string   `json:"account_reason,omitempty" jsonschema:"why this account, for the user"`
				BackupAccountID  string   `json:"backup_account_id,omitempty" jsonschema:"of the same provider; only for when the account has no free session at the start of the task"`
				Model            string   `json:"model,omitempty" jsonschema:"needed; from list_models"`
				ModelReason      string   `json:"model_reason,omitempty" jsonschema:"why this model, for the user"`
				Effort           string   `json:"effort,omitempty" jsonschema:"from list_models"`
				MCPs             []string `json:"mcps,omitempty" jsonschema:"ids from list_mcps that this agent may use itself, only those it needs"`
				Skills           []string `json:"skills,omitempty" jsonschema:"names from get_skills that this task needs; few"`
				MaxMinutes       int      `json:"max_minutes,omitempty" jsonschema:"how long the agent may work without a pause; default 120, at most 1440"`
				DependsOn        []string `json:"depends_on,omitempty" jsonschema:"keys of tasks earlier in this list that must be done first"`
			} `json:"tasks" jsonschema:"1 to 50, those that others depend on first"`
		}) (any, error) {
			if err := c.Need(connection.Agent); err != nil {
				return nil, err
			}
			if in.Title == "" || len([]rune(in.Title)) > 200 || len(in.IdempotencyKey) > 200 || len(in.Tasks) == 0 || len(in.Tasks) > task.MaxTasks || in.MaxParallel < 0 || in.MaxParallel > task.MaxParallel {
				return nil, bad("title is needed, with at most 200 characters, 1 to %d tasks, and max_parallel 1 to %d", task.MaxTasks, task.MaxParallel)
			}
			if in.MaxParallel == 0 {
				in.MaxParallel = 3
			}
			inputs, keys := make([]task.Input, len(in.Tasks)), make([]string, len(in.Tasks))
			made := map[uuid.UUID]string{} // the work folder, by server
			for i, t := range in.Tasks {
				n := i + 1
				if t.Title == "" || len([]rune(t.Title)) > 100 || t.Instructions == "" && t.InstructionsFile == "" {
					return nil, bad("task %d needs title (at most 100 characters), and instructions or instructions_file", n)
				}
				for _, long := range []string{t.Instructions, t.Criteria, t.CheckCommand, t.InstructionsFile, t.Branch, t.AccountReason, t.ModelReason} {
					if len(long) > maxInput {
						return nil, bad("a text of task %d is longer than %d characters", n, maxInput)
					}
				}
				if t.MaxMinutes == 0 {
					t.MaxMinutes = task.DefaultMinutes
				}
				if t.MaxMinutes < 1 || t.MaxMinutes > task.MaxMinutes {
					return nil, bad("max_minutes of task %d must be 1 to %d", n, task.MaxMinutes)
				}
				server, err := s.server(ctx, c, t.ServerID)
				if err != nil {
					return nil, err
				}
				account, err := s.choice(ctx, c, t.AccountID, t.Model)
				if err != nil {
					return nil, err
				}
				if t.WorkingDirectory == "" {
					if made[server.ID] == "" {
						if made[server.ID], err = s.workFolder(ctx, c, server, ""); err != nil {
							return nil, err
						}
					}
					t.WorkingDirectory = made[server.ID]
				}
				mcps, _, err := s.mcps(ctx, c, t.MCPs)
				if err != nil {
					return nil, err
				}
				if err := s.Skills.Check(ctx, c.Connection.OwnerID, t.Skills); err != nil {
					return nil, err
				}
				input := task.Input{Title: t.Title, Instructions: t.Instructions, InstructionsFile: t.InstructionsFile, Criteria: t.Criteria, CheckCommand: t.CheckCommand,
					ServerID: server.ID, WorkingDirectory: t.WorkingDirectory, Branch: t.Branch, AccountID: account, AccountReason: t.AccountReason,
					Model: t.Model, ModelReason: t.ModelReason, Effort: t.Effort, MCPs: mcps, Skills: t.Skills, MaxMinutes: t.MaxMinutes}
				if t.BackupAccountID != "" {
					backup, err := s.account(c, t.BackupAccountID)
					if err != nil {
						return nil, err
					}
					input.BackupAccountID = &backup
				}
				if t.Key != "" && slices.Contains(keys, t.Key) {
					return nil, bad("the key %q is used twice", t.Key)
				}
				for _, key := range t.DependsOn {
					place := slices.Index(keys[:i], key)
					if key == "" || place < 0 {
						return nil, bad("task %d depends on %q, which is not the key of an earlier task", n, key)
					}
					input.DependsOn = append(input.DependsOn, place)
				}
				keys[i], inputs[i] = t.Key, input
			}
			l, err := s.Tasks.Create(ctx, c.Grant, in.IdempotencyKey, in.Title, in.MaxParallel, inputs)
			if err != nil {
				return nil, err
			}
			return viewList(l), nil
		})

	type listsIn struct {
		Active bool `json:"active,omitempty" jsonschema:"only lists that are not done or cancelled"`
	}
	add(s, tool{name: "list_tasks", title: "Task lists", about: "The last task lists of this connection, from every chat, with the state of each task.", reads: true},
		func(ctx context.Context, c *call, in listsIn) (any, error) {
			filter := task.Filter{}
			if in.Active {
				filter.Active = &in.Active
			}
			lists, err := s.lists(ctx, c, filter, 20)
			return map[string]any{"task_lists": lists}, err
		})

	type taskIn struct {
		TaskID string `json:"task_id"`
	}
	// view is a task with its attempts. Without full it leaves out most of what the model
	// wrote itself or reads twice.
	view := func(ctx context.Context, id uuid.UUID, full bool) (any, error) {
		t, runs, err := s.Tasks.Task(ctx, id)
		if err != nil {
			return nil, err
		}
		attempts := make([]attempt, len(runs))
		for i := range runs {
			r := ai.ViewRun(&runs[i])
			attempts[i] = attempt{runs[i].SessionID, r.Account, r.Model, r.ModelUsed, r.Effort, r.State, runs[i].Problem, action.Cut(runs[i].Message, 5000), r.Usage, r.StartedAt, r.EndedAt}
			if !full && runs[i].Message == t.Summary {
				attempts[i].LastMessage = ""
			} else if !full {
				attempts[i].LastMessage = action.Cut(runs[i].Message, 500)
			}
		}
		if !full {
			t.Instructions, t.Summary = action.Cut(t.Instructions, 300), action.Cut(t.Summary, maxBrief)
		}
		return struct {
			*task.Task
			Attempts []attempt `json:"attempts"` // the last first
		}{t, attempts}, nil
	}
	add(s, tool{name: "get_task", title: "Task", about: "Everything about a task: its instructions, report, results (commits, pull requests, files, and tests that its agent listed), check, usage, and every attempt with its account, model, and session. Long texts are cut and end with …; full returns them whole.", reads: true},
		func(ctx context.Context, c *call, in struct {
			taskIn
			Full bool `json:"full,omitempty"`
		}) (any, error) {
			t, err := s.task(ctx, c, in.TaskID, false)
			if err != nil {
				return nil, err
			}
			return view(ctx, t.ID, in.Full)
		})

	type waitIn struct {
		TaskListID string `json:"task_list_id"`
		Revision   int64  `json:"revision,omitempty" jsonschema:"the revision you know; returns at once when the list is newer"`
		Seconds    int    `json:"seconds,omitempty" jsonschema:"at most 20, the default"`
	}
	add(s, tool{name: "wait_for_tasks", title: "Wait for tasks", about: "Waits until something changed in a task list after the given revision, and returns the list. Without a change it returns only the status. To wait until the tasks need you use wait_for_work instead: they go on without you.", reads: true},
		func(ctx context.Context, c *call, in waitIn) (any, error) {
			id, err := s.list(ctx, c, "task_list_id", in.TaskListID, false)
			if err != nil {
				return nil, err
			}
			if in.Seconds <= 0 {
				in.Seconds = int(maxWait.Seconds())
			}
			waiting, cancel := waitFor(ctx, in.Seconds)
			defer cancel()
			l, err := s.Tasks.Wait(waiting, id, in.Revision)
			if err != nil {
				return nil, err
			}
			if l.Revision <= in.Revision {
				return map[string]any{"task_list_id": l.ID, "status": l.Status, "revision": l.Revision, "changed": false}, nil
			}
			return struct {
				listView
				Changed bool `json:"changed"`
			}{viewList(l), true}, nil
		})

	type updateIn struct {
		controller
		taskIn
		Passed  *bool    `json:"passed,omitempty" jsonschema:"your judgment after you looked at the work yourself, for a task in review or failed: true makes it done and starts what waits for it"`
		Note    string   `json:"note,omitempty" jsonschema:"what is wrong, when passed is false"`
		Summary *string  `json:"summary,omitempty" jsonschema:"what came out, for the user and later chats"`
		Links   []string `json:"links,omitempty" jsonschema:"for example of the pull request"`
	}
	add(s, tool{name: "record_task_update", title: "Record a result", about: "Stores your judgment, a summary, or links of a task. What an agent says of its own work is no proof: look at the changes or run the tests before you set passed."},
		func(ctx context.Context, c *call, in updateIn) (any, error) {
			if in.Summary != nil && len(*in.Summary) > maxInput || len(in.Note) > 5000 || len(in.Links) > 20 || slices.ContainsFunc(in.Links, func(l string) bool { return len(l) > 2000 }) {
				return nil, bad("summary may have %d characters, note 5000, and there may be 20 links", maxInput)
			}
			t, err := s.task(ctx, c, in.TaskID, true)
			if err != nil {
				return nil, err
			}
			if _, err := s.Tasks.Update(ctx, t.ID, task.Update{Passed: in.Passed, Note: in.Note, Links: in.Links, Summary: in.Summary}); err != nil {
				return nil, err
			}
			return view(ctx, t.ID, false)
		})

	type retryIn struct {
		controller
		taskIn
		AccountID string  `json:"account_id,omitempty" jsonschema:"another account; empty keeps it"`
		Model     string  `json:"model,omitempty" jsonschema:"needed with another provider; empty keeps it"`
		Effort    *string `json:"effort,omitempty"`
		Note      string  `json:"note,omitempty" jsonschema:"what the agent should do differently; it is told the output of a failed check too"`
	}
	add(s, tool{name: "retry_task", title: "Try a task again", about: "Starts a task again that failed, was cancelled, or is in review. With the same account the agent goes on with its conversation. You can do this twice for a task; after that the user decides.", destroys: true},
		func(ctx context.Context, c *call, in retryIn) (any, error) {
			if err := c.Need(connection.Agent); err != nil {
				return nil, err
			}
			if len(in.Note) > 5000 {
				return nil, bad("note may have 5000 characters")
			}
			t, err := s.task(ctx, c, in.TaskID, true)
			if err != nil {
				return nil, err
			}
			again := task.Again{Note: in.Note, Effort: in.Effort}
			if in.AccountID != "" {
				id, err := s.account(c, in.AccountID)
				if err != nil {
					return nil, err
				}
				again.AccountID = &id
			}
			if in.Model != "" {
				again.Model = &in.Model
			}
			if _, err := s.Tasks.Retry(ctx, t.ID, again); err != nil {
				return nil, err
			}
			return view(ctx, t.ID, false)
		})

	type pauseIn struct {
		controller
		TaskListID string `json:"task_list_id"`
		Resume     bool   `json:"resume,omitempty" jsonschema:"true goes on with a list that you paused"`
	}
	add(s, tool{name: "pause_tasks", title: "Pause tasks", free: true, about: "Starts no more tasks of a list; running ones end by themselves. With resume it goes on, unless a person paused the list."},
		func(ctx context.Context, c *call, in pauseIn) (any, error) {
			id, err := s.list(ctx, c, "task_list_id", in.TaskListID, true)
			if err != nil {
				return nil, err
			}
			do := s.Tasks.Pause
			if in.Resume {
				do = s.Tasks.Resume
			}
			l, err := do(ctx, id)
			if err != nil {
				return nil, err
			}
			return viewList(l), nil
		})

	type cancelIn struct {
		controller
		TaskListID string   `json:"task_list_id"`
		TaskIDs    []string `json:"task_ids,omitempty" jsonschema:"only these; empty cancels the whole list"`
	}
	add(s, tool{name: "cancel_tasks", title: "Cancel tasks", free: true, about: "Cancels tasks that are not done, and ends their agents. Files that they changed stay as they are.", destroys: true},
		func(ctx context.Context, c *call, in cancelIn) (any, error) {
			id, err := s.list(ctx, c, "task_list_id", in.TaskListID, true)
			if err != nil {
				return nil, err
			}
			var ids []uuid.UUID
			for _, text := range in.TaskIDs {
				one, err := parseID("task_ids", text)
				if err != nil {
					return nil, err
				}
				ids = append(ids, one)
			}
			l, err := s.Tasks.Cancel(ctx, id, ids)
			if err != nil {
				return nil, err
			}
			return viewList(l), nil
		})
}

// recentTasks is for get_work_context.
func (s *Server) recentTasks(ctx context.Context, c *call, filter terminal.Filter) ([]listView, error) {
	return s.lists(ctx, c, task.Filter{ChatID: filter.ChatID, ProjectID: filter.ProjectID}, 5)
}
