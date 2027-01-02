// Package mcp lets AI apps use Jentera through the Model Context Protocol. A tool may do
// what its connection may do (package connection), and never more than the owner of the
// connection. Nothing here approves sudo, changes permissions, or gives a secret.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/action"
	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/approval"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/files"
	"github.com/alphanusa/public_jentera_be/core/mcphub"
	"github.com/alphanusa/public_jentera_be/core/role"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/core/skill"
	"github.com/alphanusa/public_jentera_be/core/task"
	"github.com/alphanusa/public_jentera_be/core/terminal"
	"github.com/alphanusa/public_jentera_be/core/wake"
)

// maxWait is how long one call may wait. Apps and proxies give up after 30 to 60 seconds.
const maxWait = 20 * time.Second

// Tokens tells which connection a token belongs to: core.ErrNotFound for none.
type Tokens interface {
	Verify(ctx context.Context, token string) (connectionID uuid.UUID, expires time.Time, err error)
}

// AuditLog returns the last entries of a connection, newest first.
type AuditLog func(ctx context.Context, connectionID uuid.UUID, limit int) ([]audit.Log, error)

// Deps are the parts of Jentera that the tools use.
type Deps struct {
	// Tokens knows the apps that use Handler.
	Tokens Tokens
	// Known knows the apps that use Serve, by the name they give themselves. An app that it
	// gives an error sees which tools there are, and each answers with that error.
	Known       func(ctx context.Context, app string) (connectionID uuid.UUID, err error)
	Connections *connection.Service
	Servers     *server.Service
	Terminals   *terminal.Service
	Sessions    func(ctx context.Context, filter terminal.Filter, limit int) ([]terminal.Record, error)
	Files       *files.Service
	Actions     *action.Service
	Approvals   *approval.Service
	Emergency   *emergency.Service
	AI          *ai.Service
	Tasks       *task.Service
	MCPs        *mcphub.Service
	Skills      *skill.Service
	Wake        *wake.Service
	Audit       *audit.Service
	AuditLog    AuditLog
	Name        string // of this Jentera
	Version     string
	URL         string // of the web app, without a slash at the end
	// MetadataURL says how to get a token.
	MetadataURL string
	// LoginWanted tells a user that an account should log in, on a page of the web app.
	LoginWanted func(ctx context.Context, userID, accountID uuid.UUID, what, page string)
}

// Server answers the MCP requests.
type Server struct {
	Deps
	sdk *sdk.Server

	mu   sync.Mutex
	once map[string]*answer // by connection, tool, and idempotency key
}

func New(deps Deps) *Server {
	s := &Server{Deps: deps, once: map[string]*answer{}}
	can := &sdk.ServerCapabilities{}
	can.AddExtension(tasksExtension, nil)
	if s.events() {
		can.AddExtension(eventsExtension, nil)
	}
	s.sdk = sdk.NewServer(&sdk.Implementation{Name: "jentera", Title: "Jentera " + deps.Name, Version: deps.Version}, &sdk.ServerOptions{Instructions: instructions, Capabilities: can})
	s.addContext()
	s.addServers()
	s.addSessions()
	s.addCommands()
	s.addFiles()
	s.addAgents()
	s.addTasks()
	s.addReviews()
	s.addHub()
	s.addSkills()
	s.addWake()
	return s
}

const instructions = `Jentera runs terminals, commands, and AI coding agents on the user's servers.

` + role.Lead + `

1. Call register_controller first, with a label for this chat, and pass the controller_id it returns to the other tools. Call it again with the same label to continue later.
2. What a tool returns stays in this chat and uses up its limit again with every later message. So:
   - After you start agents or tasks, call wait_for_work once. When nothing is ready, do what its what_next says and end your turn. Never ask for a state again and again, with any tool: the work goes on without you, and your app may wake this chat when something is ready. If your app can subscribe to MCP events, as ChatGPT can, offer the user once per chat to subscribe this chat to work.ready with its controller_id, before the work starts.
   - For what an agent did read get_agent_status, not its terminal. Ask agents for a short report without logs.
   - Answers are short. truncated, or … at the end of a text, says that something was left out. Ask for it with full only when you need it, for example to find an error.
3. The user follows along in Jentera, so say what you are going to do before you do it: one short sentence in their language, as purpose of register_controller or with set_purpose. What you do until the next set_purpose is shown under it, and without one the tools that change something refuse. Call set_purpose again when you start something else, and with step for each part of larger work, such as "bikin navbar". The purpose of the other tools is optional.
4. list_servers shows what each server is for. Ask the user when it is unclear which one to use. request_access asks them for more.
5. Plain sudo does not work. For a command that needs root, do what sudo_advice of get_server says: where sudo is active, write jentera-sudo instead of sudo. It waits until a person allows it in Jentera; nothing here can approve it, and list_approvals shows the state. Where sudo is off or held, only the user can change that, so give them the steps of sudo_advice.
6. A user can take control of a session at any time. Then wait, or use request_handover. When a tool says that AI is stopped, stop, and tell the user.
7. Divide larger work into small tasks with create_tasks. You choose the account and model of each; nothing is chosen or replaced for you. When an account hits a limit, decide yourself what to do.
8. list_mcps shows other MCP servers that you may use. For work with many calls, such as a design in Penpot, give the server to an agent with mcps, so that nothing of it passes through you.
9. Keep all work in one place, unless the user or existing work says otherwise: the work_folder of this chat (register_controller), inside the project_folder of each server (list_servers). Leave working_directory empty to start there; Jentera makes it.
   - A git repository gets its own folder: <work_folder>/<repository>. Before you clone, look whether it is there already, with get_work_context and in the work folder, and use that one.
   - Notes go to <work_folder>/catatan, never into a repository that did not ask for them.
   - Docker compose files stay in their repository. Without one they go to <work_folder>/<service>.
   - A chat without a project has a folder of its own in _tanpa-project. When its work becomes something to keep, call register_controller again with the controller_id and a project_name, and move what is in the old folder to the new work_folder. Stop a compose project before moving it with docker compose down, never with -v, and keep its old project name with "name:" in its file: its named volumes belong to that name. Check that the data is there after the move.
   - Never delete a folder in _tanpa-project unless the user asks for it.
   - In the folders of your access, "project_folder" stands for the project folder of each server.
10. GitHub needs no login on the servers. Git over https, https://github.com/OWNER/REPO.git and not git@github.com, gets its access from Jentera in every terminal and command, for the repos that the user opened. The first use of a repo waits until the user allows it, so give it time. For gh write GH_TOKEN=$(git github-token) gh ... in the folder of the clone.`

// Handler returns the HTTP handler of the MCP address. Every request brings its token, and
// no state is kept between requests, so a restart of Jentera breaks no app.
func (s *Server) Handler() http.Handler {
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s.sdk },
		// The origin of the request says nothing here: the token does.
		&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true})
	verify := func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		id, expires, err := s.Tokens.Verify(ctx, token)
		var grant *connection.Grant
		if err == nil {
			grant, err = s.Connections.Grant(ctx, id)
		}
		if errors.Is(err, core.ErrNotFound) {
			return nil, auth.ErrInvalidToken
		}
		if err != nil {
			return nil, err
		}
		return &auth.TokenInfo{Expiration: expires, UserID: id.String(), Extra: map[string]any{"grant": grant}}, nil
	}
	return auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{ResourceMetadataURL: s.MetadataURL})(handler)
}

// Serve answers one app that talks over a stream, as with stdio, until either side closes
// it. Such an app has no token: its name stands for it.
func (s *Server) Serve(ctx context.Context, stream io.ReadWriteCloser) error {
	session, err := s.sdk.Connect(ctx, &sdk.IOTransport{Reader: stream, Writer: stream}, nil)
	if err != nil {
		return err
	}
	return session.Wait()
}

// grant returns what the app behind a request may do.
func (s *Server) grant(ctx context.Context, req request) (*connection.Grant, error) {
	if extra := req.GetExtra(); extra != nil && extra.TokenInfo != nil {
		return extra.TokenInfo.Extra["grant"].(*connection.Grant), nil
	}
	name := ""
	if app := req.ClientInfo(); app != nil {
		name = app.Name
	}
	id, err := s.Known(ctx, name)
	if err != nil {
		return nil, err
	}
	return s.Connections.Grant(ctx, id)
}

// call is one use of a tool.
type call struct {
	*connection.Grant
	chat *core.Ref // nil when the tool was not told
	// folder is where the chat works, below the project folder of a server.
	folder string
	// role is the version of the guide of its role that the chat has.
	role string
}

// tool describes a tool. The hints are for the apps, which ask their user less about a
// tool that only reads.
type tool struct {
	name, title, about string
	reads              bool // changes nothing
	destroys           bool // can remove something
	// A tool that changes something can only be used for a purpose that the AI told
	// (audit.Service.Begin), so that the user can follow it.
	logged bool // reads, but is in the audit log, so it needs a purpose too
	free   bool // needs none: it stops something, or is how the purpose is told
}

// controller is embedded by the tools that act for a chat.
type controller struct {
	ControllerID string `json:"controller_id" jsonschema:"from register_controller"`
}

func (c controller) controllerID() string { return c.ControllerID }

// keyed is embedded by the tools that make something new.
type keyed struct {
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"any unique text; a repeated call with the same key within an hour returns the first result"`
}

func (k keyed) idempotencyKey() string { return k.IdempotencyKey }

// add registers a tool. Everything that is true for all of them is checked here.
func add[In any](s *Server, t tool, run func(ctx context.Context, c *call, in In) (any, error)) {
	open := false
	hints := &sdk.ToolAnnotations{Title: t.title, ReadOnlyHint: t.reads, OpenWorldHint: &open}
	if !t.reads {
		hints.DestructiveHint = &t.destroys
	}
	sdk.AddTool(s.sdk, &sdk.Tool{Name: t.name, Title: t.title, Description: t.about, Annotations: hints},
		func(ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, any, error) {
			grant, err := s.grant(ctx, req)
			if err != nil {
				return nil, nil, forModel(t.name, err)
			}
			c := &call{Grant: grant}
			result, err := s.run(ctx, t, c, in, func(ctx context.Context) (any, error) { return run(ctx, c, in) })
			if err != nil {
				return nil, nil, forModel(t.name, err)
			}
			if own, ok := result.(*sdk.CallToolResult); ok { // of another MCP server
				return own, nil, nil
			}
			return nil, result, nil
		})
}

func (s *Server) run(ctx context.Context, t tool, c *call, in any, run func(context.Context) (any, error)) (any, error) {
	if err := c.Active(); err != nil {
		return nil, err
	}
	if !t.reads {
		if err := s.Emergency.Check(); err != nil {
			return nil, err
		}
	}
	if in, ok := in.(interface{ controllerID() string }); ok {
		id, err := parseID("controller_id", in.controllerID())
		if err != nil {
			return nil, err
		}
		chat, err := s.Connections.Chat(ctx, c.Grant, id)
		if errors.Is(err, core.ErrNotFound) {
			return nil, core.NewError(http.StatusBadRequest, "unknown_controller", "controller_id is not a chat of this connection. Call register_controller first")
		}
		if err != nil {
			return nil, err
		}
		c.chat, c.folder, c.role = &core.Ref{ID: chat.ID, Name: chat.Label}, chat.WorkFolder(), chat.RoleVersion
		if t.name != waitTool {
			s.Wake.Confirm(ctx, chat.ID)
		}
	}
	// The owner answers for what their connection does, and the log says that it was AI.
	ctx = core.WithActor(ctx, core.Ref{ID: c.Connection.OwnerID, Name: c.Connection.OwnerName})
	via := core.Via{Connection: c.Ref(), Chat: c.chat}
	if c.chat != nil && !t.free && (t.logged || !t.reads) {
		doing, err := s.Audit.Latest(ctx, c.chat.ID)
		if err != nil {
			return nil, err
		}
		if doing == nil || !doing.Open() {
			return nil, audit.ErrPurpose
		}
		via.Activity, via.Step = &doing.ID, doing.StepID
	}
	ctx = core.WithVia(ctx, via)
	if in, ok := in.(interface{ idempotencyKey() string }); ok && in.idempotencyKey() != "" {
		return s.onlyOnce(ctx, c.Connection.ID.String()+" "+t.name+" "+in.idempotencyKey(), run)
	}
	return run(ctx)
}

// forModel turns an error into what the model reads.
func forModel(name string, err error) error {
	var known *core.APIError
	switch {
	case errors.As(err, &known):
		text := known.Message + " (" + known.Code + ")"
		if known.Data != nil {
			text += "\n" + encode(known.Data)
		}
		return errors.New(text)
	case errors.Is(err, core.ErrNotFound):
		return errors.New("not found (not_found)")
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("took too long, and it may still have happened: check before trying again (timeout)")
	}
	slog.Error("An MCP tool failed", "tool", name, "error", err)
	return errors.New("internal error of Jentera: tell the user (internal_error)")
}

func bad(format string, args ...any) error {
	return core.NewError(http.StatusBadRequest, "validation_error", fmt.Sprintf(format, args...))
}

func parseID(field, text string) (uuid.UUID, error) {
	id, err := uuid.Parse(text)
	if err != nil {
		return id, bad("%s is not an id", field)
	}
	return id, nil
}

// answer is the result of a call that may be repeated.
type answer struct {
	done   chan struct{}
	result any
	err    error
}

// onlyOnce runs f for the first call with key and gives the others its result. A failure
// is not kept, so the call can be repeated.
func (s *Server) onlyOnce(ctx context.Context, key string, f func(context.Context) (any, error)) (any, error) {
	s.mu.Lock()
	a := s.once[key]
	if a == nil {
		a = &answer{done: make(chan struct{})}
		s.once[key] = a
		s.mu.Unlock()
		a.result, a.err = f(ctx)
		close(a.done)
		forget := func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.once, key)
		}
		if a.err != nil {
			forget()
		} else {
			time.AfterFunc(time.Hour, forget)
		}
		return a.result, a.err
	}
	s.mu.Unlock()
	select {
	case <-a.done:
		return a.result, a.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// waitFor turns the seconds that a model asked for into a deadline.
func waitFor(ctx context.Context, seconds int) (context.Context, context.CancelFunc) {
	wait := min(max(time.Duration(seconds)*time.Second, 0), maxWait)
	return context.WithTimeout(ctx, wait)
}

func purpose(text string) string { return action.Cut(strings.TrimSpace(text), 1000) }
