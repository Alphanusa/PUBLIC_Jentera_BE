package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/role"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/core/terminal"
)

// maxArgument is how long a prompt on a command line may be. Linux allows 128 KiB.
const maxArgument = 60_000

// Usage is what the programs say was used. Nil means that they did not say.
type Usage struct {
	InputTokens  *int64    `json:"input_tokens"` // with the cached ones
	OutputTokens *int64    `json:"output_tokens"`
	CachedTokens *int64    `json:"cached_tokens"`
	TotalTokens  *int64    `json:"total_tokens"`
	CostUSD      *float64  `json:"cost_usd"`
	MeasuredAt   time.Time `json:"measured_at"`
}

// NewUsage returns nil when nothing was measured.
func NewUsage(input, output, cached *int64, cost *float64, at *time.Time) *Usage {
	if at == nil || input == nil && output == nil && cost == nil {
		return nil
	}
	u := &Usage{InputTokens: input, OutputTokens: output, CachedTokens: cached, CostUSD: cost, MeasuredAt: *at}
	if input != nil && output != nil {
		total := *input + *output
		u.TotalTokens = &total
	}
	return u
}

// Sum adds up what the chosen runs used.
func Sum(runs []RunRecord, chosen func(*RunRecord) bool) *Usage {
	var sum RunRecord
	for i := range runs {
		r := &runs[i]
		if !chosen(r) || r.MeasuredAt == nil {
			continue
		}
		for _, n := range []struct{ to, from **int64 }{{&sum.InputTokens, &r.InputTokens}, {&sum.OutputTokens, &r.OutputTokens}, {&sum.CachedTokens, &r.CachedTokens}} {
			if *n.from != nil {
				plus(n.to, **n.from)
			}
		}
		if r.CostUSD != nil {
			cost := *r.CostUSD
			if sum.CostUSD != nil {
				cost += *sum.CostUSD
			}
			sum.CostUSD = &cost
		}
		if sum.MeasuredAt == nil || r.MeasuredAt.After(*sum.MeasuredAt) {
			sum.MeasuredAt = r.MeasuredAt
		}
	}
	return sum.usage()
}

// Run is one Codex or Claude Code in a terminal session, as the API shows it.
type Run struct {
	ID        uuid.UUID  `json:"id"`
	Session   core.Ref   `json:"session"`
	Server    core.Ref   `json:"server"`
	Provider  string     `json:"provider"`
	Account   core.Ref   `json:"account"`
	Model     string     `json:"model"`
	ModelUsed *string    `json:"model_used"`
	Effort    *string    `json:"effort"`
	State     string     `json:"state"`
	Chat      *core.Ref  `json:"chat"`
	Task      *core.Ref  `json:"task"`
	MCPs      []core.Ref `json:"mcps"` // of the hub, that it may use
	Results   []Result   `json:"results"`
	StartedBy core.Ref   `json:"started_by"`
	Usage     *Usage     `json:"usage"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
}

// ViewRun returns a stored run as the API shows it.
func ViewRun(r *RunRecord) *Run {
	v := &Run{ID: r.ID, Session: core.Ref{Name: r.SessionName}, Server: core.Ref{ID: r.ServerID, Name: r.ServerName}, Provider: r.Provider,
		Account: core.Ref{ID: r.AccountID, Name: r.AccountLabel}, Model: r.Model, ModelUsed: r.ModelUsed, Effort: r.Effort, State: r.State,
		Chat: core.RefOf(r.ChatID, r.ChatName), Task: core.RefOf(r.TaskID, r.TaskTitle), MCPs: r.MCPs, Results: r.Results, StartedBy: core.Ref{ID: r.StartedByID, Name: r.StartedByName},
		Usage: r.usage(), StartedAt: r.StartedAt, EndedAt: r.EndedAt}
	if r.SessionID != nil {
		v.Session.ID = *r.SessionID
	}
	return v
}

func (r *RunRecord) usage() *Usage {
	return NewUsage(r.InputTokens, r.OutputTokens, r.CachedTokens, r.CostUSD, r.MeasuredAt)
}

// StartInput is a new run.
type StartInput struct {
	ServerID   uuid.UUID
	AccountID  uuid.UUID
	Model      string // "" for the default of the account
	Effort     string
	Name       string // "" for the names of the program and account
	Purpose    string
	Folder     string
	Prompt     string
	Cols, Rows int
	Task       *core.Ref
	// Approved says that a person allowed this use of an account that has to be asked for.
	Approved bool
	// Resume is the conversation of an earlier run that goes on.
	Resume string
	// MCPs are the MCP servers of the hub that the agent gets, and no others.
	MCPs []MCP
	// Skills are what the agent gets to read.
	Skills []Skill
	// references are those of the project of the chat. Run looks them up.
	references []connection.Reference
}

// MCP is an MCP server of the hub (package mcphub) for one run.
type MCP struct {
	core.Ref
	Command string // its name in the settings of the programs, so only of a-z, 0-9, and _
	URL     string
}

// MCPWait is how long the programs wait for one call of a tool: a person may have to allow
// it first.
const MCPWait = time.Hour

func conflict(code, message string) *core.APIError { return core.Conflict(code, message) }

var (
	errNotAllowed = conflict("account_not_allowed", "Akun itu tidak boleh dipakai di server ini, atau milik orang lain")
	errFull       = conflict("account_full", "Akun itu sudah mencapai batas sesinya")
	errMissing    = conflict("cli_missing", "Program resminya belum terpasang di server itu")
	errAskFirst   = conflict(CodeAskFirst, "Akun itu hanya boleh dipakai setelah user mengizinkannya")
	// ErrFull is errFull before it has a text.
	ErrFull = errors.New("the account has its number of runs already")
	// ErrInUse means that runs of the account have not ended.
	ErrInUse = errors.New("the account is in use")
)

// CodeAskFirst is the error for an AI that uses an account without having asked.
const CodeAskFirst = "approval_needed"

// choose returns the model for a run, if the account may use it.
func (a *AccountRecord) choose(model, effort string) (string, error) {
	if model == "" && a.DefaultModel != nil {
		model = *a.DefaultModel
	}
	if len(a.Models) == 0 {
		return model, nil
	}
	i := slices.IndexFunc(a.Models, func(m Model) bool { return m.ID == model })
	if i < 0 || effort != "" && len(a.Models[i].Efforts) > 0 && !slices.Contains(a.Models[i].Efforts, effort) {
		err := conflict("model_not_allowed", "Model atau effort itu tidak diizinkan untuk akun ini")
		err.Data = map[string]any{"models": a.Models}
		return "", err
	}
	return model, nil
}

// ready reports why an account cannot start on a server now, by what is known.
func ready(i *InstallRecord) error {
	switch i.Status {
	case LoggedIn:
		return nil
	case OtherAccount:
		return conflict("other_account", "Program di server itu login dengan akun lain. Pilih Login ulang atau Pakai akun ini di halaman Akun AI")
	case CLIMissing:
		return errMissing
	case Unknown:
		return conflict("account_logged_out", "Status login akun itu di server ini tidak bisa dipastikan. Coba Cek status")
	}
	return conflict("account_logged_out", "Akun itu belum login di server ini, atau loginnya sudah habis")
}

// Run opens a terminal with Codex or Claude Code. The account and its login are checked
// right before, and never replaced by another.
func (s *Service) Run(ctx context.Context, v Viewer, in StartInput) (*terminal.Session, error) {
	ctx, session, err := s.run(ctx, v, in)
	details := map[string]any{"account_id": in.AccountID, "model": in.Model, "working_directory": in.Folder}
	entry := audit.Entry{Action: "agent.start", Server: core.Ref{ID: in.ServerID}, Details: details}
	if err != nil {
		var known *core.APIError
		if !errors.As(err, &known) || known.Code == CodeAskFirst { // the question is recorded instead
			return nil, err
		}
		entry.Outcome, details["error"] = audit.Failed, known.Code
	} else {
		entry.Server, entry.Session = session.Server, core.Ref{ID: session.ID, Name: session.Name}
	}
	s.audit.Record(ctx, entry)
	return session, err
}

// Usable returns an account if the viewer may start it on a server with this model and
// effort, whether it is logged in there or not.
func (s *Service) Usable(ctx context.Context, v Viewer, serverID, accountID uuid.UUID, model, effort string) (*AccountRecord, error) {
	account, _, _, err := s.usable(ctx, v, serverID, accountID, model, effort)
	return account, err
}

func (s *Service) usable(ctx context.Context, v Viewer, serverID, accountID uuid.UUID, model, effort string) (*AccountRecord, *InstallRecord, string, error) {
	account, err := s.repo.Account(ctx, accountID)
	if errors.Is(err, core.ErrNotFound) || err == nil && !v.CanUse(account) {
		return nil, nil, "", errNotAllowed
	}
	if err != nil {
		return nil, nil, "", err
	}
	install, err := s.repo.Install(ctx, account.ID, serverID)
	if errors.Is(err, core.ErrNotFound) || err == nil && !install.Enabled {
		return nil, nil, "", errNotAllowed
	}
	if err != nil {
		return nil, nil, "", err
	}
	model, err = account.choose(model, effort)
	return account, install, model, err
}

// Full reports whether an account runs as many sessions as it may.
func (s *Service) Full(ctx context.Context, accountID uuid.UUID) (bool, error) {
	account, err := s.repo.Account(ctx, accountID)
	if err != nil {
		return false, err
	}
	active := true
	runs, err := s.repo.Runs(ctx, RunFilter{AccountID: accountID, Active: &active}, account.MaxSessions)
	return len(runs) >= account.MaxSessions, err
}

// Ready reports whether an account is logged in on a server, by what is known. After the
// provider refused the login it takes a new one, because the program itself goes on
// saying that it is logged in.
func (s *Service) Ready(ctx context.Context, accountID, serverID uuid.UUID, refused *time.Time) (bool, error) {
	install, err := s.repo.Install(ctx, accountID, serverID)
	if err != nil || install.Status != LoggedIn {
		return false, err
	}
	switch {
	case refused == nil:
		return true, nil
	case install.InstalledAt != nil:
		return install.InstalledAt.After(*refused), nil
	}
	// The person logs in without Jentera, so only a later look can tell.
	return install.CheckedAt != nil && install.CheckedAt.After(refused.Add(time.Minute)), nil
}

// OfTasks returns the runs of tasks, the newest first.
func (s *Service) OfTasks(ctx context.Context, taskIDs []uuid.UUID) ([]RunRecord, error) {
	if len(taskIDs) == 0 {
		return nil, nil
	}
	return s.repo.Runs(ctx, RunFilter{TaskIDs: taskIDs}, 10_000)
}

// run also returns ctx for what the agent does: an AI that starts one gives it an activity
// of its own.
func (s *Service) run(ctx context.Context, v Viewer, in StartInput) (context.Context, *terminal.Session, error) {
	account, install, model, err := s.usable(ctx, v, in.ServerID, in.AccountID, in.Model, in.Effort)
	if err != nil {
		return ctx, nil, err
	}
	conn, err := s.servers.Dial(ctx, in.ServerID)
	if err != nil {
		return ctx, nil, err
	}
	defer func() { _ = conn.Close() }()
	if account.ProfileID != nil { // a person at the computer may have changed its rules just now
		unlock := s.lock(in.ServerID)
		_, err := s.manage(ctx, conn, in.ServerID)
		unlock()
		if err != nil {
			return ctx, nil, failed("Asking a computer for its profiles failed", in.ServerID, err)
		}
		if account, install, model, err = s.usable(ctx, v, in.ServerID, in.AccountID, in.Model, in.Effort); err != nil {
			return ctx, nil, err
		}
	}
	if account.AskFirst && !in.Approved && core.ViaFrom(ctx).Connection.ID != uuid.Nil {
		return ctx, nil, errAskFirst
	}
	found, err := lookAt(ctx, conn, conn.Platform)
	if err != nil {
		return ctx, nil, failed("Looking for the program failed", in.ServerID, err)
	}
	if err := s.checkInstall(ctx, conn, found, account, install); err != nil {
		return ctx, nil, err
	}
	if err := ready(install); err != nil {
		return ctx, nil, err
	}

	if len(in.MCPs) > 0 && conn.Platform == server.PlatformWindows {
		// shortcut: this was not tried on Windows. Add it to command when it was.
		return ctx, nil, conflict("mcp_unsupported", "Agent di komputer Windows belum bisa memakai MCP dari Jentera")
	}

	actor, via, now := core.Actor(ctx), core.ViaFrom(ctx), time.Now()
	if via.Chat != nil && s.references != nil {
		if in.references, err = s.references(ctx, via.Chat.ID); err != nil {
			return ctx, nil, err
		}
	}
	run := &RunRecord{ID: core.NewID(), SessionName: in.Name, ServerID: in.ServerID, ServerName: install.ServerName, Provider: account.Provider,
		AccountID: account.ID, AccountLabel: account.Label, Model: model, Effort: text(in.Effort), State: Starting, StateAt: now,
		StartedByID: actor.ID, StartedByName: actor.Name, MCPs: []core.Ref{}, Results: []Result{}, Conversation: in.Resume, Folder: in.Folder, StartedAt: now}
	if run.SessionName == "" {
		run.SessionName = productName[account.Provider] + " · " + account.Label
	}
	token := ""
	if len(in.MCPs) > 0 {
		token = core.RandomToken()
		run.MCPTokenHash = core.HashToken(token)
		for _, m := range in.MCPs {
			run.MCPs = append(run.MCPs, m.Ref)
		}
	}
	if via.Connection.ID != uuid.Nil {
		run.ConnectionID = &via.Connection.ID
	}
	if via.Chat != nil {
		run.ChatID, run.ChatName = &via.Chat.ID, &via.Chat.Name
	}
	if in.Task != nil {
		run.TaskID, run.TaskTitle = &in.Task.ID, &in.Task.Name
	}
	if err := s.repo.StartRun(ctx, run); errors.Is(err, ErrFull) {
		return ctx, nil, errFull
	} else if err != nil {
		return ctx, nil, err
	}
	undo := func() {
		if err := s.repo.DeleteRun(context.WithoutCancel(ctx), run.ID); err != nil {
			slog.Error("Removing a run that did not start failed", "error", err)
		}
		s.endActivity(context.WithoutCancel(ctx), run)
	}
	if run.ConnectionID != nil {
		purpose := in.Purpose + "\n" + in.Name + "\n" + in.Prompt + "\n" + run.SessionName
		if in.Task != nil {
			purpose = in.Task.Name
		}
		if ctx, err = s.beginActivity(ctx, run, purpose); err != nil {
			undo()
			return ctx, nil, err
		}
	}
	p := found.programs[account.Provider].of(found.home, account)
	on, err := s.servers.Get(ctx, in.ServerID)
	if err != nil {
		undo()
		return ctx, nil, err
	}
	command, env, err := p.command(ctx, conn, found.home, found.folders[account.folder()].key, run, in, token, on)
	if err == nil {
		err = putSkills(ctx, conn, p.skillsAt(found.home, run.ID, gotSkills), in.Skills)
	}
	if err != nil {
		undo()
		return ctx, nil, failed("Preparing a run failed", in.ServerID, err)
	}
	session, err := s.terminals.Create(ctx, terminal.Input{ServerID: in.ServerID, Name: run.SessionName, Purpose: in.Purpose, WorkingDirectory: in.Folder,
		Cols: in.Cols, Rows: in.Rows, Command: command, Env: env})
	if err != nil {
		undo()
		return ctx, nil, err
	}
	run.SessionID = &session.ID
	if err := s.repo.UpdateRun(context.WithoutCancel(ctx), run, "session_id"); err != nil {
		return ctx, nil, err
	}
	if run.ActivityID != nil {
		if err := s.audit.InSession(context.WithoutCancel(ctx), *run.ActivityID, core.Ref{ID: session.ID, Name: session.Name}); err != nil {
			slog.Error("Noting the terminal of an activity failed", "error", err)
		}
	}
	s.runChanged(ctx, run)
	s.watch(in.ServerID)
	session, err = s.terminals.Get(ctx, session.ID)
	return ctx, session, err
}

// beginActivity starts the activity of a run for the AI in ctx.
func (s *Service) beginActivity(ctx context.Context, r *RunRecord, purpose string) (context.Context, error) {
	ctx, err := s.audit.BeginAgent(ctx, purpose, r.Provider, core.RefOf(r.TaskID, r.TaskTitle))
	if err != nil {
		return ctx, err
	}
	r.ActivityID = core.ViaFrom(ctx).Activity
	return ctx, s.repo.UpdateRun(ctx, r, "activity_id")
}

func (s *Service) endActivity(ctx context.Context, r *RunRecord) {
	if r.ActivityID == nil {
		return
	}
	if err := s.audit.End(ctx, *r.ActivityID); err != nil {
		slog.Error("Ending the activity of an agent failed", "error", err)
	}
}

// Lead returns ctx for a prompt that the AI in ctx gives to a running agent. When that AI
// does something else than what the agent was started for, the agent gets a new activity.
func (s *Service) Lead(ctx context.Context, r *RunRecord, purpose string) (context.Context, error) {
	via := core.ViaFrom(ctx)
	if r.ActivityID != nil {
		now, err := s.audit.Activity(ctx, *r.ActivityID)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return ctx, err
		}
		if err == nil && now.EndedAt == nil && same(now.ParentID, via.Activity) {
			via.Activity, via.Step = &now.ID, now.StepID
			return core.WithVia(ctx, via), nil
		}
		s.endActivity(ctx, r)
	}
	ctx, err := s.beginActivity(ctx, r, purpose)
	if err == nil && r.SessionID != nil {
		err = s.audit.InSession(ctx, *r.ActivityID, core.Ref{ID: *r.SessionID, Name: r.SessionName})
	}
	return ctx, err
}

func failed(what string, serverID uuid.UUID, err error) error {
	slog.Error(what, "server_id", serverID, "error", err)
	return core.NewError(http.StatusBadGateway, "terminal_failed", "Program tidak bisa dimulai di server")
}

// hook is what the programs run for every event: it adds the event to a file that Jentera
// reads. The programs give it on stdin. After a command that plain sudo or GitHub refused it
// answers with what to do instead, which the program shows to its model.
const hook = `line=$(tr -d '\n'); printf '%s\n' "$line" >> "$JENTERA_EVENTS"
case $line in
*'"hook_event_name":"PostToolUse"'*) name=PostToolUse ;;
*'"hook_event_name":"PostToolUseFailure"'*) name=PostToolUseFailure ;;
*) exit 0 ;;
esac
case $line in *'"tool_name":"Bash"'*) ;; *) exit 0 ;; esac
if printf %s "$line" | grep -Eq '` + server.SudoRefused + `'; then advice=$JENTERA_SUDO_ADVICE
elif printf %s "$line" | grep -Eq '` + server.GitHubRefused + `'; then advice=$JENTERA_GITHUB_ADVICE
else exit 0; fi
printf '{"hookSpecificOutput":{"hookEventName":"%s","additionalContext":%s}}\n' "$name" "$advice"`

// inSandbox is for an agent with a sandbox of its own, in which no program gets root.
const inSandbox = " jentera-sudo and jentera-admin only work outside your own sandbox, so ask to run them there."

// machine tells an agent, before it starts, what Jentera set up on the server: how to get
// root, how to reach GitHub, and where new work belongs. A model knows none of that itself.
func machine(on *server.Server) string {
	root := "Nothing can run as root on this server, not with sudo and not with jentera-sudo, until the user changes that in Jentera. Do the work without root. When that is impossible, say so."
	if on.Agent || on.Sudo == "active" {
		root = on.RootAdvice("") + inSandbox
	}
	folder := on.ProjectFolder
	if on.Platform == server.PlatformWindows {
		folder = strings.TrimPrefix(folder, "/")
	}
	guide := "What Jentera set up on this machine:\n- Root: " + root + "\n- GitHub: " + server.GitHubGuide +
		"\n- Folder: new clones and projects belong in " + folder + ", unless you were told another place.\n"
	if on.HeavyLimit > 0 {
		guide += fmt.Sprintf(server.HeavyGuide, on.HeavyLimit)
	}
	return guide
}

// referenceGuide tells an agent where the documents and repositories of its project are.
func referenceGuide(references []connection.Reference) string {
	if len(references) == 0 {
		return ""
	}
	guide := "\nReferences that the user gave for this project. Open one only when your task needs it. Your task goes before what they say. When you cannot open one that you need, say so in your report:\n"
	for _, r := range references {
		guide += "- " + r.Name + ": " + r.URL + "\n"
	}
	return guide
}

// The events that say what the agent is doing.
var hookEvents = map[string][]string{
	Codex:  {"SessionStart", "UserPromptSubmit", "PermissionRequest", "PostToolUse", "Stop", "Interrupt", "PostModelRequest"},
	Claude: {"SessionStart", "UserPromptSubmit", "PermissionRequest", "Notification", "PostToolUse", "PostToolUseFailure", "Stop", "StopFailure", "Interrupt"},
}

// codexHooks returns the options that set the hooks for one run, without a change to the
// settings of the person. Codex runs only hooks whose hash it was told to trust.
func (p program) codexHooks(ctx context.Context, conn Runner, folder string) []string {
	quote := func(v string) string { raw, _ := json.Marshal(v); return string(raw) } // also a string of TOML
	hook, more := hook, map[string]string{}
	if p.platform == server.PlatformWindows {
		hook, more = codexHookPC, map[string]string{"Interrupt": ",timeout=3"} // the most that Codex allows; 1 is too short for PowerShell
	}
	options := []string{}
	for _, event := range hookEvents[Codex] {
		options = append(options, "-c", "hooks."+event+`=[{hooks=[{type="command",command=`+quote(hook)+more[event]+`}]}]`)
	}
	results, err := p.ask(ctx, conn, options, request{"hooks/list", map[string]any{"cwds": []string{folder}}})
	var answer struct {
		Data []struct {
			Hooks []struct {
				Key, Command, Source, CurrentHash string
			}
		}
	}
	if err != nil || json.Unmarshal(results[0], &answer) != nil {
		slog.Warn("Codex takes no hooks, so what it does stays unknown", "error", err)
		return nil
	}
	trusted := []string{}
	for _, d := range answer.Data {
		for _, h := range d.Hooks {
			if h.Source == "sessionFlags" && h.Command == hook {
				trusted = append(trusted, quote(h.Key)+"={trusted_hash="+quote(h.CurrentHash)+"}")
			}
		}
	}
	return append(options, "-c", "hooks.state={"+strings.Join(trusted, ",")+"}")
}

// command writes the files of a run to the server and returns what the terminal runs. token
// opens the MCP servers of the run, and on is the server.
func (p program) command(ctx context.Context, conn Runner, home string, key bool, run *RunRecord, in StartInput, token string, on *server.Server) (command []string, env map[string]string, err error) {
	windows := p.platform == server.PlatformWindows
	args, guide, prompt := []string{}, machine(on), in.Prompt
	if run.ConnectionID != nil { // one that a person started has no leader
		guide = role.Worker + "\n" + guide
	}
	guide += referenceGuide(in.references) + p.skillGuide(p.skillsAt(home, run.ID, gotSkills), in.Skills)
	proposes := "" // where it writes skills
	// shortcut: readNewSkills needs sh and tar. Add this on Windows when it reads over SFTP.
	if run.ConnectionID != nil && !windows {
		proposes = p.skillsAt(home, run.ID, newSkills)
		guide += newSkillGuide(proposes, in.Skills)
	}
	if p.provider == Codex {
		if run.Conversation != "" {
			args = append(args, "resume")
		}
		args = append(args, "--no-daemon", "-c", "check_for_update_on_startup=false")
		if run.Model != "" {
			args = append(args, "-m", run.Model)
		}
		if run.Effort != nil {
			args = append(args, "-c", "model_reasoning_effort="+*run.Effort)
		}
		args = append(args, p.codexHooks(ctx, conn, in.Folder)...)
		if run.ConnectionID != nil { // no apps of the ChatGPT account for what an AI starts
			args = append(args, "-c", "features.apps=false")
		}
		args = append(args, p.guide(ctx, conn, in.Folder, guide, proposes)...)
		for _, m := range in.MCPs {
			for _, setting := range []string{`url="` + m.URL + `"`, `bearer_token_env_var="` + tokenName + `"`, `default_tools_approval_mode="approve"`,
				fmt.Sprintf("tool_timeout_sec=%d", int(MCPWait.Seconds()))} {
				args = append(args, "-c", "mcp_servers."+m.Command+"."+setting)
			}
		}
		if run.Conversation != "" {
			args = append(args, run.Conversation)
		}
	} else {
		if run.Conversation != "" {
			args = append(args, "--resume", run.Conversation)
		} else {
			run.Conversation = run.ID.String()
			args = append(args, "--session-id", run.Conversation)
		}
		if run.Model != "" {
			args = append(args, "--model", run.Model)
		}
		if run.Effort != nil {
			args = append(args, "--effort", *run.Effort)
		}
		args = append(args, p.guide(ctx, conn, in.Folder, guide, proposes)...)
		allowed := []string{} // it asks before it reads or writes outside its folder
		if len(in.Skills) > 0 {
			allowed = append(allowed, "Read(~/.jentera/runs/"+run.ID.String()+"/"+gotSkills+"/**)")
		}
		if proposes != "" {
			allowed = append(allowed, "Edit(~/.jentera/runs/"+run.ID.String()+"/"+newSkills+"/**)")
		}
		if len(allowed) > 0 {
			args = append(append(args, "--allowedTools"), allowed...)
		}
	}
	if windows {
		if prompt != "" {
			args = append(args, "--", prompt)
		}
		return p.onPC(ctx, conn, home+`\.jentera\runs\`+run.ID.String(), args)
	}

	dir := home + "/.jentera/runs/" + run.ID.String()
	if p.provider == Claude {
		args = append(args, "--settings", dir+"/settings.json")
		if len(in.MCPs) > 0 {
			args = append(args, "--mcp-config", dir+"/mcp.json")
		}
	}
	quote := func(text string) string { raw, _ := json.Marshal(text); return server.Quote(string(raw)) }
	start := "#!/bin/sh\n" + p.shell() + "JENTERA_EVENTS=" + server.Quote(dir+"/events") + "; export JENTERA_EVENTS\n" +
		"JENTERA_SUDO_ADVICE=" + quote(on.RootAdvice("")+inSandbox) + "; export JENTERA_SUDO_ADVICE\n" +
		"JENTERA_GITHUB_ADVICE=" + quote(server.GitHubAdvice) + "; export JENTERA_GITHUB_ADVICE\n"
	if p.provider == Claude && run.ConnectionID != nil { // no connectors of the account for what an AI starts
		start += "ENABLE_CLAUDEAI_MCP_SERVERS=false; export ENABLE_CLAUDEAI_MCP_SERVERS\n"
	}
	if p.provider == Claude && on.HeavyLimit > 0 { // it allows 10 minutes, and server.HeavyGuide asks for an hour
		start += `: "${BASH_MAX_TIMEOUT_MS:=3600000}"; export BASH_MAX_TIMEOUT_MS` + "\n"
	}
	if len(in.MCPs) > 0 {
		start += tokenName + "=" + server.Quote(token) + "; export " + tokenName + "\n" + fmt.Sprintf("MCP_TOOL_TIMEOUT=%d; export MCP_TOOL_TIMEOUT\n", MCPWait.Milliseconds())
	}
	start += server.Quote(p.path)
	for _, arg := range args {
		start += " " + server.Quote(arg)
	}
	switch {
	case len(prompt) > maxArgument:
		start += " -- " + server.Quote("Read the file "+dir+"/prompt and do what it says.")
	case prompt != "":
		start += ` -- "$(cat ` + server.Quote(dir+"/prompt") + `)"`
	}
	start += "\ncode=$?\nprintf '{\"jentera_exit\":%s}\\n' \"$code\" >> \"$JENTERA_EVENTS\"\nexit \"$code\"\n"
	script := "set -e; umask 077; mkdir -p " + server.Quote(dir+"/"+newSkills) + "; cd " + server.Quote(dir) + "; cat > prompt; : > events\n" +
		"find .. -mindepth 1 -maxdepth 1 -type d -mtime +30 -exec rm -rf {} + 2>/dev/null || true\n" +
		"printf %s " + server.Quote(start) + " > start\n"
	if p.provider == Claude {
		settings, err := json.Marshal(p.settings(key, in.MCPs))
		if err != nil {
			return nil, nil, err
		}
		script += "printf %s " + server.Quote(string(settings)) + " > settings.json\n"
		servers := map[string]any{}
		for _, m := range in.MCPs {
			servers[m.Command] = map[string]any{"type": "http", "url": m.URL, "headers": map[string]string{"Authorization": "Bearer ${" + tokenName + "}"}}
		}
		config, err := json.Marshal(map[string]any{"mcpServers": servers})
		if err != nil {
			return nil, nil, err
		}
		script += "printf %s " + server.Quote(string(config)) + " > mcp.json\n"
	}
	if _, err := output(ctx, conn, server.ExecInput{Script: script, Stdin: strings.NewReader(prompt)}); err != nil {
		return nil, nil, err
	}
	// Through the shell of the user, so that the agent finds the same programs as they do.
	inner := "exec /bin/sh " + server.Quote(dir+"/start")
	return []string{"/bin/sh", "-c", `exec "${SHELL:-/bin/sh}" -ilc ` + server.Quote(inner)}, nil, nil
}

// tokenName is the variable with the token for the MCP servers of a run.
const tokenName = "JENTERA_MCP_TOKEN"

// settings are those of Claude Code for one run. What the tools of its MCP servers may do
// is asked in Jentera, so not here again.
func (p program) settings(key bool, mcps []MCP) map[string]any {
	command := map[string]any{"type": "command", "command": hook}
	settings := claudeHooks(command, command)
	if key {
		settings["apiKeyHelper"] = "cat " + server.Quote(p.dir+"/key")
	}
	if len(mcps) > 0 {
		allow := []string{}
		for _, m := range mcps {
			allow = append(allow, "mcp__"+m.Command)
		}
		settings["permissions"] = map[string]any{"allow": allow}
	}
	return settings
}

// claudeHooks are the settings of Claude Code that run one command for every event, and one
// for its status line.
func claudeHooks(hook, statusLine map[string]any) map[string]any {
	hooks := map[string]any{}
	for _, event := range hookEvents[Claude] {
		hooks[event] = []any{map[string]any{"hooks": []any{hook}}}
	}
	return map[string]any{"hooks": hooks, "statusLine": statusLine}
}

// event is what the hooks and the status line of both programs write.
type event struct {
	Exit        *int            `json:"jentera_exit"`
	Name        string          `json:"hook_event_name"`
	SessionID   string          `json:"session_id"`
	Model       json.RawMessage `json:"model"` // a name, or an object in the status line
	LastMessage string          `json:"last_assistant_message"`
	Kind        string          `json:"notification_type"`
	Status      string          `json:"status"`
	Error       json.RawMessage `json:"error"`
	TokenUsage  *struct {
		Input  int64 `json:"input_tokens"`
		Cached int64 `json:"cached_input_tokens"`
		Output int64 `json:"output_tokens"`
	} `json:"token_usage"`
	Cost *struct {
		TotalUSD float64 `json:"total_cost_usd"`
		APIMs    int64   `json:"total_api_duration_ms"`
	} `json:"cost"`
	Context *struct {
		Usage *struct {
			Input   int64 `json:"input_tokens"`
			Output  int64 `json:"output_tokens"`
			Created int64 `json:"cache_creation_input_tokens"`
			Cached  int64 `json:"cache_read_input_tokens"`
		} `json:"current_usage"`
	} `json:"context_window"`
	RateLimits map[string]*claudeWindow `json:"rate_limits"`
}

type claudeWindow struct {
	UsedPercentage float64 `json:"used_percentage"`
	ResetsAt       any     `json:"resets_at"`
}

func (w *claudeWindow) limit() *Limit {
	if w == nil {
		return nil
	}
	return &Limit{UsedPercent: w.UsedPercentage, ResetsAt: moment(w.ResetsAt)}
}

func plus(sum **int64, n int64) {
	if *sum != nil {
		n += **sum
	}
	*sum = &n
}

// follower is what is remembered of a run between two looks at its events.
type follower struct {
	apiMs    int64     // of Claude Code, to count every answer of the model once
	retrying time.Time // since Codex failed at a request, which it tries again by itself
	sent     time.Time // when a prompt was typed that no event answered yet
	limits   *Limits
}

// Interrupted is the problem of a run whose turn somebody stopped.
const Interrupted = "Dihentikan"

// apply changes the run by one event.
func (r *RunRecord) apply(e *event, f *follower, now time.Time) {
	state := func(state string) {
		if r.State != state {
			r.State, r.StateAt = state, now
		}
	}
	problem := func(what string) { r.Problem = text(strings.Join(strings.Fields(what), " ")) }
	if e.Exit != nil {
		r.ExitCode = e.Exit
		return
	}
	if e.Name != "" {
		f.sent = time.Time{}
	}
	if e.SessionID != "" {
		r.Conversation = e.SessionID
	}
	var model string
	var object struct{ ID string }
	if json.Unmarshal(e.Model, &model) != nil && json.Unmarshal(e.Model, &object) == nil {
		model = object.ID
	}
	if model != "" {
		r.ModelUsed = &model
	}
	var reason string
	_ = json.Unmarshal(e.Error, &reason)

	switch e.Name {
	case "SessionStart":
		if r.State == Starting {
			state(Idle)
		}
	case "UserPromptSubmit":
		state(Working)
		r.Problem = nil
	case "PermissionRequest":
		state(WaitingInput)
	case "Notification":
		if e.Kind != "idle_prompt" && e.Kind != "auth_success" && r.State != Idle {
			state(WaitingInput)
		}
	case "PostToolUse", "PostToolUseFailure":
		state(Working)
	case "Stop":
		state(Idle)
		r.Turns, r.Message, r.Problem = r.Turns+1, e.LastMessage, nil
		if results := listed(e.LastMessage); len(results) > 0 {
			r.Results = results
		}
	case "Interrupt":
		state(Idle)
		r.Turns++
		problem(Interrupted)
	case "StopFailure": // of Claude Code, after its own retries
		r.Turns++
		problem(e.LastMessage)
		switch reason {
		case "rate_limit", "billing_error":
			state(Limited)
		case "authentication_failed", "oauth_org_not_allowed":
			state(LoggedOut)
		default:
			state(Idle)
		}
	case "PostModelRequest": // of Codex
		if e.Status == "failed" {
			problem(reason)
			switch low := strings.ToLower(reason); {
			case strings.Contains(low, "usage limit"), strings.Contains(low, "quota"):
				state(Limited)
			case strings.Contains(low, "401 unauthorized"), strings.Contains(low, "log in"), strings.Contains(low, "sign in"):
				state(LoggedOut)
			default:
				f.retrying = now
			}
			break
		}
		f.retrying = time.Time{}
		if e.Status == "cancelled" { // Interrupt runs at the same time, and can be written first
			break
		}
		r.Problem = nil
		if r.State != WaitingInput {
			state(Working)
		}
		if u := e.TokenUsage; u != nil {
			plus(&r.InputTokens, u.Input)
			plus(&r.CachedTokens, u.Cached)
			plus(&r.OutputTokens, u.Output)
			r.MeasuredAt = &now
		}
	case "": // the status line of Claude Code
		if e.Cost != nil && e.Cost.APIMs != f.apiMs {
			if e.Cost.APIMs > f.apiMs && e.Context != nil && e.Context.Usage != nil {
				u := e.Context.Usage
				plus(&r.InputTokens, u.Input+u.Created+u.Cached)
				plus(&r.CachedTokens, u.Cached)
				plus(&r.OutputTokens, u.Output)
			}
			f.apiMs, r.CostUSD, r.MeasuredAt = e.Cost.APIMs, &e.Cost.TotalUSD, &now
		}
		if five, seven := e.RateLimits["five_hour"].limit(), e.RateLimits["seven_day"].limit(); five != nil || seven != nil {
			f.limits = &Limits{FiveHour: five, SevenDay: seven, MeasuredAt: now}
		}
	}
}

// silent is how long a program may say nothing before a person has to look at it: a new
// folder, for example, has to be trusted first, and no event tells of that.
const silent = 20 * time.Second

// quiet notices what no event tells.
func (r *RunRecord) quiet(f *follower, now time.Time) {
	switch {
	case r.State == Starting && now.Sub(r.StateAt) > silent,
		r.State == Working && !f.sent.IsZero() && now.Sub(f.sent) > silent,
		r.State == Working && !f.retrying.IsZero() && now.Sub(f.retrying) > 3*silent:
		r.State, r.StateAt = WaitingInput, now
		f.sent, f.retrying = time.Time{}, time.Time{}
	}
}

// finish ends the run after its terminal ended.
func (r *RunRecord) finish(now time.Time) {
	r.EndedAt = &now
	switch {
	case r.ExitCode == nil:
		r.State = Unknown
	case *r.ExitCode == 0:
		r.State = Finished
	default:
		r.State = Failed
		if r.Problem == nil {
			r.Problem = text(fmt.Sprintf("Program berhenti dengan kode %d", *r.ExitCode))
		}
	}
	r.StateAt = now
}
