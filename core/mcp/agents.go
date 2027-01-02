package mcp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/action"
	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/connection"
)

// enterAfter is how long a program gets to take a pasted text before Enter.
const enterAfter = 300 * time.Millisecond

// viewer is the owner of the connection, for what they may do with accounts.
func (c *call) viewer() ai.Viewer {
	return ai.Viewer{ID: c.Connection.OwnerID, Permissions: c.Owner}
}

// accountServer is an account on a server, as a model sees it.
type accountServer struct {
	Server    core.Ref   `json:"server"`
	Priority  int        `json:"priority"`
	Status    string     `json:"status"`
	ExpiresAt *time.Time `json:"login_expires_at,omitempty"`
	CheckedAt *time.Time `json:"checked_at"`
}

// accountView is an AI account as a model sees it. It says nothing of who is logged in.
type accountView struct {
	ID           uuid.UUID       `json:"id"`
	Provider     string          `json:"provider"`
	Label        string          `json:"label"`
	Kind         string          `json:"kind"`
	Note         string          `json:"note_of_user,omitempty"`
	AskFirst     bool            `json:"ask_first,omitempty"`
	Plan         *string         `json:"plan"`
	MaxSessions  int             `json:"max_sessions"`
	Running      int             `json:"running_sessions"`
	Queued       int             `json:"queued_tasks"`
	Models       []ai.Model      `json:"allowed_models"`
	DefaultModel *string         `json:"default_model"`
	Limits       any             `json:"limits"` // of the provider
	Last24Hours  *ai.Usage       `json:"used_last_24_hours"`
	UsedByChat   bool            `json:"used_by_this_app,omitempty"`
	Servers      []accountServer `json:"servers"`
}

// accounts returns the accounts that the connection may use.
func (s *Server) accounts(ctx context.Context, c *call) ([]accountView, error) {
	list, err := s.AI.List(ctx, c.viewer())
	if err != nil {
		return nil, err
	}
	views := []accountView{}
	for _, a := range list {
		if !*a.CanUse || !c.Account(a.ID) {
			continue
		}
		v := accountView{ID: a.ID, Provider: a.Provider, Label: a.Label, Kind: a.Kind, Note: a.Note, AskFirst: a.AskFirst, Plan: a.Plan, MaxSessions: a.MaxSessions, Running: len(a.Active), Queued: a.Queued,
			Models: a.Models, DefaultModel: a.DefaultModel, Limits: "unknown", Last24Hours: a.Today, Servers: []accountServer{}}
		if a.Limits != nil {
			v.Limits = a.Limits
		}
		v.UsedByChat = slices.ContainsFunc(a.ChatConnections, func(r core.Ref) bool { return r.ID == c.Connection.ID })
		for _, on := range a.Servers {
			if c.Server(on.Server.ID) {
				v.Servers = append(v.Servers, accountServer{Server: on.Server, Priority: on.Priority, Status: on.Status, ExpiresAt: on.ExpiresAt, CheckedAt: on.CheckedAt})
			}
		}
		views = append(views, v)
	}
	return views, nil
}

// account checks an account that a model chose.
func (s *Server) account(c *call, id string) (uuid.UUID, error) {
	parsed, err := parseID("account_id", id)
	if err == nil && !c.Account(parsed) {
		err = core.Conflict("account_not_allowed", "This connection may not use that account. list_ai_accounts shows the ones it may use")
	}
	return parsed, err
}

// choice is account for work that needs a model too. Without one of them the model gets
// what it can choose from: Jentera chooses nothing.
func (s *Server) choice(ctx context.Context, c *call, account, model string) (uuid.UUID, error) {
	missing := core.NewError(http.StatusBadRequest, "choice_missing", "Choose account_id and model yourself. These are the accounts you may use; list_models has the models of each")
	if account == "" {
		accounts, err := s.accounts(ctx, c)
		if err != nil {
			return uuid.Nil, err
		}
		missing.Data = accounts
		return uuid.Nil, missing
	}
	id, err := s.account(c, account)
	if err != nil || model != "" {
		return id, err
	}
	models, _, err := s.AI.Models(ctx, id, false)
	if err != nil {
		return id, err
	}
	missing.Message, missing.Data = "Choose a model yourself. These are the models of the account", models
	return id, missing
}

// approval uses up what the user allowed for one use of an account. ask is the question to
// put to them when ai.Service.Run says that it needs one.
func (s *Server) approval(ctx context.Context, c *call, account uuid.UUID, server core.Ref, folder, why string) (ask connection.Ask, approval uuid.UUID, err error) {
	name, err := s.AI.Name(ctx, account)
	if errors.Is(err, core.ErrNotFound) {
		return ask, uuid.Nil, nil // Run knows what to say
	}
	if err != nil {
		return ask, uuid.Nil, err
	}
	why, _, _ = strings.Cut(strings.TrimSpace(why), "\n")
	ask = connection.Ask{Kind: connection.KindAccount, Object: &core.Ref{ID: account, Name: name}, Server: &server, Folder: &folder, Reason: action.Cut(why, 300)}
	approval, err = s.Connections.Use(ctx, c.Grant, c.chat, ask)
	return ask, approval, err
}

// askFirst asks the user for one use of an account, and is the error that tells the model.
func (s *Server) askFirst(ctx context.Context, c *call, ask connection.Ask) error {
	request, err := s.Connections.RequestAccess(ctx, c.Grant, c.chat, ask)
	if err != nil {
		return err
	}
	needed := core.Conflict(ai.CodeAskFirst, "The user wants to be asked before every use of this account. Jentera asks them now. Poll get_access_request with the id below, and call start_agent again when it is approved. When it is denied, do not ask again: choose another account or talk to the user")
	needed.Data = map[string]any{"request_id": request.ID, "status": request.Status, "account": request.Account, "server": request.Server, "folder": request.Folder}
	return needed
}

// agents is what list_servers and get_server say about the agents of a server.
func (s *Server) agents(ctx context.Context, c *call, serverID uuid.UUID, full bool) any {
	if !c.Can(connection.Agent) {
		return nil
	}
	on, err := s.AI.Server(ctx, c.viewer(), serverID)
	if err != nil {
		return nil
	}
	type usable struct {
		ID       uuid.UUID `json:"id"`
		Provider string    `json:"provider"`
		Label    string    `json:"label"`
		Status   string    `json:"status"`
		Note     string    `json:"note_of_user,omitempty"`
		AskFirst bool      `json:"ask_first,omitempty"`
	}
	view := map[string]any{}
	accounts := []usable{}
	for _, a := range on.Accounts {
		if a.Enabled && a.CanUse && c.Account(a.ID) {
			accounts = append(accounts, usable{a.ID, a.Provider, a.Label, a.Status, a.Note, a.AskFirst})
		}
	}
	view["accounts_by_priority"] = accounts
	if full {
		view["programs"] = on.CLIs
	}
	return view
}

// agent returns the run in a session that the connection may see.
func (s *Server) agent(ctx context.Context, c *call, id string) (*ai.RunRecord, error) {
	t, err := s.session(ctx, c, id)
	if err != nil {
		return nil, err
	}
	r, err := s.AI.OfSession(ctx, t.Record().ID)
	if errors.Is(err, core.ErrNotFound) {
		return nil, core.Conflict("no_agent", "No agent runs in that session. It is a plain terminal")
	}
	return r, err
}

// runView is what an agent is doing. Its session, server, and chat are not in it: who asks
// named the session.
type runView struct {
	State      string    `json:"state"`
	StateSince time.Time `json:"state_since"`
	Next       string    `json:"what_next"`
	Problem    *string   `json:"problem,omitempty"`
	Turns      int       `json:"turns"`
	// The rest is only there when the agent does not work: until then it is that of the
	// turn before.
	LastMessage string      `json:"last_message,omitempty"`
	Truncated   bool        `json:"truncated,omitempty"` // LastMessage is only the beginning
	Results     []ai.Result `json:"results,omitempty"`
	Account     *core.Ref   `json:"account,omitempty"`
	Model       string      `json:"model,omitempty"`
	ModelUsed   *string     `json:"model_used,omitempty"`
	Effort      *string     `json:"effort,omitempty"`
	Usage       *ai.Usage   `json:"usage,omitempty"`
}

// next tells what a state means for whoever leads the agent.
var next = map[string]string{
	ai.Starting:     "It starts. Call wait_for_work once, or end your turn.",
	ai.Working:      "Nothing is asked of you. Do not ask for the state again and again: call wait_for_work once, or end your turn.",
	ai.WaitingInput: "The agent shows a question: about a permission, a new folder that it has to trust, or its task. Read it with read_output. Answer with send_keys only what is within the task; else ask the user.",
	ai.Idle:         "The turn is over. last_message of get_agent_status is its report, or a question to you. Check the work. Continue with send_agent_prompt, or close the session when the work is done.",
	ai.LoggedOut:    "The provider refused the login. Use request_login and give the user its link. The account is not replaced by another.",
	ai.Limited:      "The account hit a limit of its provider. Decide: wait for the reset in limits, start elsewhere with another account, or ask the user.",
	ai.Finished:     "The program ended.",
	ai.Failed:       "The program ended with an error; see problem and read_output.",
	ai.Unknown:      "Jentera cannot tell what the agent does. Read its screen.",
}

func viewRun(r *ai.RunRecord, full bool) runView {
	v := runView{State: r.State, StateSince: r.StateAt, Next: next[r.State], Problem: r.Problem, Turns: r.Turns}
	if r.Busy() && !full {
		return v
	}
	run, limit := ai.ViewRun(r), maxBrief
	if full {
		limit = 20_000
	}
	v.LastMessage = action.Cut(r.Message, limit)
	v.Truncated = utf8.RuneCountInString(r.Message) > limit
	v.Results, v.Account, v.Model, v.ModelUsed, v.Effort, v.Usage = run.Results, &run.Account, run.Model, run.ModelUsed, run.Effort, run.Usage
	return v
}

// paste types a text as one piece, so that its line breaks do not send it.
func paste(text string) []byte {
	text = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ReplaceAll(text, "\r\n", "\n"))
	return []byte("\x1b[200~" + text + "\x1b[201~")
}

// waitAgent waits while the agent of a session works. It reports whether that says enough:
// with now also when an agent is there that waits already.
func (s *Server) waitAgent(ctx context.Context, sessionID uuid.UUID, now bool) bool {
	r, err := s.AI.OfSession(ctx, sessionID)
	if err != nil || !r.Busy() {
		return err == nil && now
	}
	_, err = s.AI.Wait(ctx, sessionID)
	return err == nil
}

func (s *Server) addAgents() {
	add(s, tool{name: "list_ai_accounts", title: "AI accounts", about: "The Codex and Claude Code accounts that this connection may use: where each is logged in, how many sessions it runs and may run, its limits as the provider last said, and its allowed models (empty means all). You decide which to use: follow note_of_user, prefer a lower priority number, which the user set per server, and look at the limits. With ask_first the user has to agree every time: start_agent asks them for you, and so does each task.", reads: true},
		func(ctx context.Context, c *call, _ struct{}) (any, error) {
			accounts, err := s.accounts(ctx, c)
			return map[string]any{"accounts": accounts}, err
		})

	type accountIn struct {
		AccountID string `json:"account_id" jsonschema:"from list_ai_accounts"`
	}
	add(s, tool{name: "list_models", title: "Models", about: "The models and efforts that the program offers for an account.", reads: true},
		func(ctx context.Context, c *call, in accountIn) (any, error) {
			id, err := s.account(c, in.AccountID)
			if err != nil {
				return nil, err
			}
			account, err := s.AI.Get(ctx, c.viewer(), id)
			if err != nil {
				return nil, err
			}
			models, at, err := s.AI.Models(ctx, id, false)
			return map[string]any{"models": models, "allowed_models": account.Models, "default_model": account.DefaultModel, "read_at": at}, err
		})

	type loginIn struct {
		controller
		AccountID string `json:"account_id"`
		ServerID  string `json:"server_id"`
	}
	add(s, tool{name: "request_login", title: "Ask for a login", about: "For an account that is not logged in on a server: returns a link to a page of Jentera. Give it to the user, who logs in there. The login itself, its codes, and its keys never come here."},
		func(ctx context.Context, c *call, in loginIn) (any, error) {
			if err := c.Need(connection.Agent); err != nil {
				return nil, err
			}
			account, err := s.account(c, in.AccountID)
			if err != nil {
				return nil, err
			}
			server, err := s.server(ctx, c, in.ServerID)
			if err != nil {
				return nil, err
			}
			name, err := s.AI.Name(ctx, account)
			if err != nil {
				return nil, err
			}
			page := "/akun-ai/login?" + url.Values{"account": {account.String()}, "server": {server.ID.String()}}.Encode()
			if s.LoginWanted != nil {
				s.LoginWanted(ctx, c.Connection.OwnerID, account, "Akun "+name+" di "+server.Name, page)
			}
			result := map[string]any{"account": name, "server": server.Name}
			if s.URL == "" {
				result["where"] = "The Jentera app on this computer told the user. It is also on its page Akun AI."
			} else {
				result["url"] = s.URL + page
			}
			return result, nil
		})

	type startIn struct {
		controller
		keyed
		ServerID         string   `json:"server_id"`
		AccountID        string   `json:"account_id,omitempty" jsonschema:"needed; from list_ai_accounts; also decides between Codex and Claude Code"`
		Model            string   `json:"model,omitempty" jsonschema:"needed; from list_models"`
		Effort           string   `json:"effort,omitempty" jsonschema:"from list_models"`
		WorkingDirectory string   `json:"working_directory,omitempty" jsonschema:"full path of an existing folder; empty is the work folder of this chat, which Jentera makes"`
		Prompt           string   `json:"prompt,omitempty" jsonschema:"the first task, complete: the agent knows nothing of this chat"`
		Name             string   `json:"name,omitempty" jsonschema:"short name of the session, for the user"`
		Purpose          string   `json:"purpose,omitempty" jsonschema:"what it is for, for the user"`
		MCPs             []string `json:"mcps,omitempty" jsonschema:"ids from list_mcps that this agent may use itself, only those it needs"`
		Skills           []string `json:"skills,omitempty" jsonschema:"names from get_skills that this work needs; few"`
	}
	add(s, tool{name: "start_agent", title: "Start Codex or Claude Code", about: "Starts Codex or Claude Code in a terminal of its own. Then call wait_for_work once, which tells you when it is ready. Ask it in the prompt for a short report instead of logs. Jentera never changes the account or model that you chose. With an account that has ask_first the first call only asks the user: poll get_access_request, and call this again with the same account, server, and folder once it is approved. For several tasks that wait for each other or for a free account, use create_tasks.", destroys: true},
		func(ctx context.Context, c *call, in startIn) (any, error) {
			if err := c.Need(connection.Agent); err != nil {
				return nil, err
			}
			server, err := s.server(ctx, c, in.ServerID)
			if err != nil {
				return nil, err
			}
			account, err := s.choice(ctx, c, in.AccountID, in.Model)
			if err != nil {
				return nil, err
			}
			if len(in.Prompt) > maxInput || len([]rune(in.Name)) > 100 {
				return nil, bad("prompt may have %d characters, and name 100", maxInput)
			}
			folder, err := s.workFolder(ctx, c, server, in.WorkingDirectory)
			if err != nil {
				return nil, err
			}
			_, mcps, err := s.mcps(ctx, c, in.MCPs)
			if err != nil {
				return nil, err
			}
			if err := s.Skills.Check(ctx, c.Connection.OwnerID, in.Skills); err != nil {
				return nil, err
			}
			skills, err := s.Skills.ForAgent(ctx, c.Connection.OwnerID, in.Skills)
			if err != nil {
				return nil, err
			}
			ask, approval, err := s.approval(ctx, c, account, core.Ref{ID: server.ID, Name: server.Name}, folder, in.Purpose+"\n"+in.Name+"\n"+in.Prompt)
			if err != nil {
				return nil, err
			}
			session, err := s.AI.Run(ctx, c.viewer(), ai.StartInput{ServerID: server.ID, AccountID: account, Model: in.Model, Effort: in.Effort, Name: strings.TrimSpace(in.Name),
				Purpose: purpose(in.Purpose), Folder: folder, Prompt: in.Prompt, Cols: 120, Rows: 40, Approved: approval != uuid.Nil, MCPs: mcps, Skills: skills})
			if err != nil && approval != uuid.Nil {
				if err := s.Connections.Unused(context.WithoutCancel(ctx), approval); err != nil {
					slog.Error("Giving back an approval failed", "request_id", approval, "error", err)
				}
			}
			if core.ErrorCode(err) == ai.CodeAskFirst { // nothing was started, so there is nothing to log
				return nil, s.askFirst(ctx, c, ask)
			}
			kind := action.KindPrompt
			if in.Prompt == "" {
				kind = action.KindOpenSession
			}
			entry := action.Entry{Kind: kind, Server: &core.Ref{ID: server.ID, Name: server.Name}, Content: in.Prompt, Purpose: purpose(in.Purpose)}
			if err == nil {
				entry.Session = &core.Ref{ID: session.ID, Name: session.Name}
			}
			s.Actions.Log(ctx, entry, err)
			if err != nil {
				return nil, err
			}
			return s.viewSession(c, session), nil
		})

	type statusIn struct {
		SessionID string `json:"session_id"`
		Seconds   int    `json:"seconds,omitempty" jsonschema:"wait up to so long, at most 20, while the agent works"`
		Full      bool   `json:"full,omitempty" jsonschema:"the whole last answer, when truncated says that it was cut"`
	}
	add(s, tool{name: "get_agent_status", title: "Agent status", about: "What the agent of a session is doing, and when it does not work its last answer, the model it really uses, and what it used. what_next says what the state asks of you. To wait for it use wait_for_work.", reads: true},
		func(ctx context.Context, c *call, in statusIn) (any, error) {
			r, err := s.agent(ctx, c, in.SessionID)
			if err != nil {
				return nil, err
			}
			if in.Seconds > 0 && r.Busy() {
				waiting, cancel := waitFor(ctx, in.Seconds)
				defer cancel()
				if r, err = s.AI.Wait(waiting, *r.SessionID); err != nil {
					return nil, err
				}
			}
			return viewRun(r, in.Full), nil
		})

	type promptIn struct {
		actIn
		Prompt  string `json:"prompt"`
		Purpose string `json:"purpose,omitempty" jsonschema:"why, for the user"`
	}
	add(s, tool{name: "send_agent_prompt", title: "Give an agent its next task", about: "Types a prompt for the agent of a session that this chat controls and sends it. Not for answering a question on its screen; use send_keys for that.", destroys: true},
		func(ctx context.Context, c *call, in promptIn) (any, error) {
			if err := c.Need(connection.Agent); err != nil {
				return nil, err
			}
			if strings.TrimSpace(in.Prompt) == "" || len(in.Prompt) > maxInput {
				return nil, bad("prompt is needed, with at most %d characters", maxInput)
			}
			t, err := s.held(ctx, c, in.SessionID)
			if err != nil {
				return nil, err
			}
			r, err := s.agent(ctx, c, in.SessionID)
			if err != nil {
				return nil, err
			}
			if r.State == ai.WaitingInput {
				return nil, core.Conflict("agent_asks", "The agent shows a question that this text would answer. Read it with read_output, and answer it with send_keys first")
			}
			if ctx, err = s.AI.Lead(ctx, r, in.Purpose+"\n"+in.Prompt); err != nil {
				return nil, err
			}
			if err := s.send(ctx, c, t, action.KindPrompt, paste(in.Prompt), in.Prompt, in.Purpose); err != nil {
				return nil, err
			}
			time.Sleep(enterAfter)
			if err := t.Input(*c.chat, []byte{'\r'}); err != nil {
				return nil, err
			}
			if err := s.AI.Prompted(ctx, r); err != nil {
				return nil, err
			}
			return viewRun(r, false), nil
		})
}
