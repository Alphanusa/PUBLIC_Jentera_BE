package mcphub

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/ai"
)

// AgentPath is where an agent reaches a server: with the id of the server after it, and
// the token of its run.
const AgentPath = "/v1/agent-mcp/"

const (
	// stepField is added to every tool that an agent sees, and does not reach the server.
	stepField = "jentera_step"
	stepAbout = "For the user, who follows along: the part of your work that this call belongs to, in two to five words of their language, such as \"Bikin navbar\". Use the same words for every call of the same part."

	// beat is how often a silent answer says that it is still there.
	beat = 15 * time.Second
	// writeFor is how long one piece of an answer may take to send.
	writeFor = time.Minute
	maxBody  = 1 << 20
)

// agent is a run that calls.
type agent struct {
	worker
	run *ai.RunRecord
	mcp *Record
}

// agentOf returns the run behind a token and the server that it asks for, as long as it may
// use it.
func (s *Service) agentOf(ctx context.Context, token string, id uuid.UUID) (*agent, error) {
	run, err := s.AI.OfMCPToken(ctx, core.HashToken(token))
	if err != nil {
		return nil, err
	}
	if run.ConnectionID == nil || run.SessionID == nil || run.ActivityID == nil || !slices.ContainsFunc(run.MCPs, func(m core.Ref) bool { return m.ID == id }) {
		return nil, core.ErrNotFound
	}
	grant, err := s.Connections.Look(ctx, *run.ConnectionID)
	if err != nil {
		return nil, err
	}
	if err := s.Emergency.Check(); err != nil {
		return nil, err
	}
	m, err := s.usable(ctx, grant, id)
	if err != nil {
		return nil, err
	}
	a := &agent{run: run, mcp: m, worker: worker{grant: grant, key: run.ID, session: &core.Ref{ID: *run.SessionID, Name: run.SessionName}}}
	a.allowed = func(ctx context.Context) error {
		_, err := s.agentOf(ctx, token, id)
		return err
	}
	return a, nil
}

// AgentHandler serves the agents at AgentPath.
func (s *Service) AgentHandler() http.Handler {
	type key struct{}
	handler := sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server { return r.Context().Value(key{}).(*sdk.Server) },
		// The origin of the request says nothing here: the token does.
		&sdk.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true, StreamKeepAlive: beat})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Until the agent goes away, which only shows when it cannot be written to.
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		id, err := uuid.Parse(strings.TrimPrefix(r.URL.Path, AgentPath))
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if err != nil || !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		a, err := s.agentOf(ctx, token, id)
		var known *core.APIError
		switch {
		case errors.Is(err, core.ErrNotFound):
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		case errors.As(err, &known):
			http.Error(w, known.Message, known.Status)
			return
		case err != nil:
			slog.Error("Checking an agent failed", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		server := s.serverFor(core.WithActor(ctx, core.Ref{ID: a.run.StartedByID, Name: a.run.StartedByName}), a)
		handler.ServeHTTP(&answer{w, http.NewResponseController(w), cancel}, r.WithContext(context.WithValue(ctx, key{}, server)))
	})
}

// answer gives every piece of a long answer its own time to be sent, and tells when nobody
// takes it any more.
type answer struct {
	http.ResponseWriter
	control *http.ResponseController
	gone    func()
}

func (a *answer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

func (a *answer) Write(p []byte) (int, error) {
	_ = a.control.SetWriteDeadline(time.Now().Add(writeFor))
	n, err := a.ResponseWriter.Write(p)
	if err != nil {
		a.gone()
	}
	return n, err
}

func (a *answer) FlushError() error {
	_ = a.control.SetWriteDeadline(time.Now().Add(writeFor))
	err := a.control.Flush()
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		a.gone()
	}
	return err
}

func (a *answer) Flush() { _ = a.FlushError() }

// serverFor stands in for the server that an agent uses: it has its name, its tools, and
// its answers. ctx is for what the agent does.
func (s *Service) serverFor(ctx context.Context, a *agent) *sdk.Server {
	about := a.mcp.Instructions
	if a.mcp.Note != "" {
		about = strings.TrimSpace(about + "\n\nThe user says about this server: " + a.mcp.Note)
	}
	server := sdk.NewServer(&sdk.Implementation{Name: a.mcp.Slug, Title: a.mcp.Name, Version: s.Version},
		&sdk.ServerOptions{Instructions: about, Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{}}})
	server.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(own context.Context, method string, req sdk.Request) (sdk.Result, error) {
			switch params := req.GetParams().(type) {
			case *sdk.ListToolsParams:
				// Claude Code refuses a list without a scope.
				return &sdk.ListToolsResult{Cacheable: sdk.Cacheable{CacheScope: "private"}, Tools: s.fresh(ctx, a.mcp).forAgent()}, nil
			case *sdk.CallToolParamsRaw:
				result, err := s.byAgent(ctx, a, params.Name, params.Arguments)
				if err != nil { // as a result, which the model reads
					result = &sdk.CallToolResult{}
					result.SetError(forModel(err))
				}
				return result, nil
			}
			return next(own, method, req)
		}
	})
	return server
}

// forModel returns what a model may read of an error.
func forModel(err error) error {
	var known *core.APIError
	switch {
	case errors.As(err, &known):
	case errors.Is(err, core.ErrNotFound):
		known = ErrNotAllowed
	case errors.Is(err, context.DeadlineExceeded):
		known = core.NewError(http.StatusGatewayTimeout, "timeout", "The call took too long, and it may still have happened: check before trying again")
	default:
		slog.Error("A call of an agent to an MCP server failed", "error", err)
		known = core.NewError(http.StatusInternalServerError, "internal_error", "Jentera has a problem of its own. Tell the user")
	}
	return known
}

// forAgent returns the tools that are not turned off, with the field for the step.
func (m *Record) forAgent() []*sdk.Tool {
	tools := []*sdk.Tool{}
	for _, t := range m.Tools {
		schema, ok := t.InputSchema.(map[string]any)
		if !ok || m.rule(t) == Off {
			continue
		}
		schema = maps.Clone(schema)
		properties, _ := schema["properties"].(map[string]any)
		properties = maps.Clone(properties)
		if properties == nil {
			properties = map[string]any{}
		}
		properties[stepField] = map[string]any{"type": "string", "description": stepAbout}
		required, _ := schema["required"].([]any)
		schema["properties"], schema["required"] = properties, append(slices.Clone(required), stepField)
		one := *t
		one.InputSchema = schema
		tools = append(tools, &one)
	}
	return tools
}

func (s *Service) byAgent(ctx context.Context, a *agent, tool string, arguments json.RawMessage) (*sdk.CallToolResult, error) {
	via := s.Audit.At(ctx, core.Via{Connection: a.grant.Ref(), Chat: core.RefOf(a.run.ChatID, a.run.ChatName)}, a.run.ActivityID)
	ctx = core.WithVia(ctx, via)
	var object map[string]json.RawMessage
	if json.Unmarshal(arguments, &object) == nil && object[stepField] != nil {
		var name string
		if json.Unmarshal(object[stepField], &name) == nil && strings.TrimSpace(name) != "" {
			step, err := s.Audit.Step(ctx, *via.Activity, name, true)
			if err != nil {
				return nil, err
			}
			via.Step = &step.ID
			ctx = core.WithVia(ctx, via)
		}
		delete(object, stepField)
		var err error
		if arguments, err = json.Marshal(object); err != nil {
			return nil, err
		}
	}
	if via.Step == nil {
		return nil, core.NewError(http.StatusBadRequest, "step_required", "Say in "+stepField+" which part of your work this is, in a few words, and repeat the call")
	}
	return s.call(ctx, &a.worker, a.mcp, Use{MCP: a.mcp.ID, Tool: tool, Arguments: arguments})
}

// Ended drops what an agent used, after its session ended.
func (s *Service) Ended(ctx context.Context, r *ai.RunRecord) {
	if len(r.MCPs) == 0 {
		return
	}
	s.drop(func(key linkKey, _ *link) bool { return key.caller == r.ID })
	if r.SessionID != nil {
		if err := s.Connections.WithdrawSession(ctx, *r.SessionID); err != nil {
			slog.Error("Taking back the questions of an agent failed", "session_id", *r.SessionID, "error", err)
		}
	}
}
