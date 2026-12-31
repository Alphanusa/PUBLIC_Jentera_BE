package mcphub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
)

const (
	// appCall and agentCall are how long a call may take. Apps give up after a minute.
	appCall   = 45 * time.Second
	agentCall = 5 * time.Minute
	// askFor is how long an agent waits for a person, a little less than its own limit
	// (ai.MCPWait).
	askFor   = 55 * time.Minute
	askEvery = 2 * time.Second

	// maxArguments is in bytes. A person has to be able to read them.
	maxArguments = 256 << 10

	keepState = 24 * time.Hour

	// An agent goes around in circles when its last calls are only one or two different
	// ones, or all failed. In a step for long, its owner is told.
	sameCalls   = 12
	failedCalls = 10
	longStep    = time.Hour
)

// worker is who calls: the app of a connection, or an agent that it started.
type worker struct {
	grant   *connection.Grant
	key     uuid.UUID // the chat or the run, which has links of its own
	session *core.Ref // of an agent
	// allowed says whether an agent may still go on. It is nil for an app, which does not
	// wait for a person but asks again later.
	allowed func(ctx context.Context) error
}

// state is what is remembered of one activity.
// shortcut: it is in memory, so after a restart the counting begins again. Store it when
// restarts become common while agents work.
type state struct {
	used     time.Time
	recent   [][sha256.Size]byte
	failures int
	calls    map[uuid.UUID]int // by server, since a person last agreed
	asked    *uuid.UUID        // the question whether to go on, for an app

	step  uuid.UUID
	since time.Time
	told  bool // that this step takes long

	restoring sync.Mutex
	restored  map[string]bool // files with a restore point
}

func (s *Service) state(activity uuid.UUID) *state {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.callers[activity]
	if st == nil {
		st = &state{calls: map[uuid.UUID]int{}, restored: map[string]bool{}}
		s.callers[activity] = st
	}
	st.used = time.Now()
	return st
}

// stuck returns why a person should look before the next call to a server, or "".
func (st *state) stuck(m *Record) string {
	different := map[[sha256.Size]byte]bool{}
	for _, call := range st.recent {
		different[call] = true
	}
	switch {
	case len(st.recent) == sameCalls && len(different) == 1:
		return "AI mengulang panggilan yang sama 12 kali berturut-turut"
	case len(st.recent) == sameCalls && len(different) == 2:
		return "12 panggilan terakhir hanya bergantian di antara dua panggilan yang sama"
	case st.failures >= failedCalls:
		return "10 panggilan terakhir semuanya gagal"
	case m.CallLimit != nil && st.calls[m.ID] >= *m.CallLimit:
		return "Batas jumlah panggilan yang kamu atur untuk MCP ini sudah tercapai"
	}
	return ""
}

func (st *state) forgive() {
	st.recent, st.failures, st.calls, st.asked = nil, 0, map[uuid.UUID]int{}, nil
}

var (
	errNoTool  = core.NewError(http.StatusNotFound, "unknown_tool", "This MCP server has no such tool, or the user turned it off")
	errDenied  = core.NewError(http.StatusForbidden, "denied", "The user refused this call. Do not try it again in another way; do something else, or talk to the user")
	errStopped = core.NewError(http.StatusForbidden, "stopped", "The user stopped this work, because it was going around in circles. Stop, and tell them how far you got. MCP servers can be used again for something else, after set_purpose")
	errNobody  = core.Conflict("no_answer", "The user did not answer in time. Try again later, or go on with something else")
	errUsed    = core.Conflict("already_used", "That approval was used already. Make the call again without request_id")
)

// needed is the error for an app whose user has to answer first.
func needed(code, message string, r *connection.AccessRequest) error {
	err := core.Conflict(code, message)
	err.Data = map[string]any{"request_id": r.ID, "status": r.Status, "mcp": r.MCP, "tool": r.Tool, "reason": r.Reason}
	return err
}

// Use is one use of a tool by an app.
type Use struct {
	MCP       uuid.UUID
	Tool      string
	Arguments json.RawMessage
	// Request is an earlier question to the user about a call. That call is made then, just
	// as they saw it.
	Request uuid.UUID
}

// Use calls a tool for the app behind a grant, for its chat and activity in ctx.
func (s *Service) Use(ctx context.Context, g *connection.Grant, in Use) (*sdk.CallToolResult, error) {
	if in.Request != uuid.Nil {
		r, err := s.Connections.AccessStatus(ctx, g, in.Request)
		if err != nil {
			return nil, err
		}
		switch chat := core.ViaFrom(ctx).Chat; {
		case r.Kind != connection.KindMCPCall || r.Session != nil || r.Chat == nil || r.Chat.ID != chat.ID:
			return nil, core.ErrNotFound
		case r.Status == connection.StatusPending:
			return nil, needed("approval_needed", "The user has not answered yet. Poll get_access_request", r)
		case r.Status == connection.StatusDenied:
			return nil, errDenied
		case r.Status != connection.StatusApproved || r.Arguments == nil:
			return nil, errUsed
		}
		in.MCP, in.Tool, in.Arguments = r.MCP.ID, *r.Tool, json.RawMessage(*r.Arguments)
	}
	m, err := s.usable(ctx, g, in.MCP)
	if err != nil {
		return nil, err
	}
	return s.call(ctx, &worker{grant: g, key: core.ViaFrom(ctx).Chat.ID}, m, in)
}

// call makes one call for a worker, for its activity in ctx.
func (s *Service) call(ctx context.Context, w *worker, m *Record, in Use) (*sdk.CallToolResult, error) {
	t := m.tool(in.Tool)
	if t == nil || m.rule(t) == Off {
		return nil, errNoTool
	}
	if len(bytes.TrimSpace(in.Arguments)) == 0 || string(in.Arguments) == "null" {
		in.Arguments = json.RawMessage("{}")
	}
	var object map[string]json.RawMessage
	if len(in.Arguments) > maxArguments || json.Unmarshal(in.Arguments, &object) != nil {
		return nil, core.NewError(http.StatusBadRequest, "validation_error", "arguments must be a JSON object of at most 256 KB")
	}
	via := core.ViaFrom(ctx)
	st := s.state(*via.Activity)
	if err := s.goOn(ctx, w, m, st); err != nil {
		return nil, err
	}
	ask := m.rule(t) == Ask && in.Request == uuid.Nil
	if ask {
		allowed, err := s.Connections.AllowedInChat(ctx, via.Chat, m.ID, t.Name)
		if err != nil {
			return nil, err
		}
		ask = !allowed
	}
	if ask {
		text := string(in.Arguments)
		request, err := s.Connections.RequestAccess(ctx, w.grant, via.Chat, connection.Ask{Kind: connection.KindMCPCall, Object: new(m.ref()), Tool: &t.Name, Arguments: &text, Session: w.session})
		if err != nil {
			return nil, err
		}
		if w.allowed == nil {
			return nil, needed("approval_needed", "The user wants to see this call first. Jentera asks them now. Poll get_access_request with the id below, and when it is approved call use_mcp_tool with only controller_id and this request_id. When it is denied, do not ask again", request)
		}
		if err := s.answer(ctx, w, request, errDenied); err != nil {
			return nil, err
		}
		in.Request = request.ID
	}
	if err := s.restore(ctx, w, m, t, st, object); err != nil {
		return nil, err
	}
	if in.Request != uuid.Nil {
		if ok, err := s.Connections.Take(ctx, in.Request); err != nil {
			return nil, err
		} else if !ok { // the same call at the same time was the one that they allowed
			return nil, errUsed
		}
	}

	limit := agentCall
	if w.session == nil {
		limit = appCall
	}
	going, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	started := time.Now()
	result, err := s.send(going, m, w.key, t.Name, in.Arguments)
	entry := audit.Entry{Action: "mcp.call", MCP: m.ref(), Notable: destroys(t), Details: map[string]any{"tool": t.Name, "arguments": shown(in.Arguments), "duration_ms": time.Since(started).Milliseconds()}}
	if w.session != nil {
		entry.Session = *w.session
	}
	problem := ""
	switch {
	case err != nil:
		problem = err.Error()
	case result.IsError:
		problem = textOf(result)
	}
	if err != nil || result.IsError {
		entry.Outcome, entry.Details["error"] = audit.Failed, cut(hide(problem), 300)
	}
	s.Audit.Record(ctx, entry)

	s.mu.Lock()
	st.calls[m.ID]++
	st.recent = append(st.recent, sha256.Sum256(slices.Concat(m.ID[:], []byte(t.Name+"\x00"), in.Arguments)))
	st.recent = st.recent[max(0, len(st.recent)-sameCalls):]
	if st.failures++; entry.Outcome != audit.Failed {
		st.failures = 0
	}
	slow := via.Step != nil && *via.Step == st.step && time.Since(st.since) > longStep && !st.told
	if slow {
		st.told = true
	}
	if via.Step != nil && *via.Step != st.step {
		st.step, st.since, st.told = *via.Step, time.Now(), false
	}
	s.mu.Unlock()
	if slow {
		s.tellSlow(ctx, w)
	}
	return result, err
}

// goOn stops a worker that goes around in circles, or that made as many calls as the user
// set, until the user says whether it may go on.
func (s *Service) goOn(ctx context.Context, w *worker, m *Record, st *state) error {
	s.mu.Lock()
	why, asked := st.stuck(m), st.asked
	s.mu.Unlock()
	if why == "" {
		return nil
	}
	var request *connection.AccessRequest
	var err error
	if asked != nil {
		request, err = s.Connections.AccessStatus(ctx, w.grant, *asked)
	} else {
		request, err = s.Connections.RequestAccess(ctx, w.grant, core.ViaFrom(ctx).Chat, connection.Ask{Kind: connection.KindMCPPause, Object: new(m.ref()), Session: w.session, Reason: why})
	}
	if err != nil {
		return err
	}
	if w.allowed != nil {
		err = s.answer(ctx, w, request, errStopped)
	} else {
		switch request.Status {
		case connection.StatusPending:
			err = needed("paused", "You seem to go around in circles, so Jentera asks the user whether you should go on. Think about what is wrong. Poll get_access_request, and repeat this call when it is approved", request)
		case connection.StatusDenied:
			err = errStopped
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		st.forgive()
	} else if w.allowed == nil {
		st.asked = &request.ID
	}
	return err
}

// answer waits until a person allowed what an agent asked for. The request is taken back
// when the agent does not wait any more.
func (s *Service) answer(ctx context.Context, w *worker, request *connection.AccessRequest, denied error) error {
	waiting, cancel := context.WithTimeout(ctx, askFor)
	defer cancel()
	tick := time.NewTicker(askEvery)
	defer tick.Stop()
	err := func() error {
		for {
			select {
			case <-waiting.Done():
				return errNobody
			case <-tick.C:
			}
			if err := w.allowed(waiting); err != nil {
				return err
			}
			now, err := s.Connections.AccessStatus(waiting, w.grant, request.ID)
			if err != nil {
				return err
			}
			switch now.Status {
			case connection.StatusApproved, connection.StatusUsed:
				return nil
			case connection.StatusDenied:
				return denied
			case connection.StatusWithdrawn:
				return errNobody
			}
		}
	}()
	if err != nil && !errors.Is(err, denied) {
		if err := s.Connections.Withdraw(context.WithoutCancel(ctx), request.ID); err != nil {
			slog.Error("Taking back a question of an agent failed", "request_id", request.ID, "error", err)
		}
	}
	return err
}

// tellSlow tells the owner that a worker is at the same step for long.
func (s *Service) tellSlow(ctx context.Context, w *worker) {
	step, err := s.Audit.StepOf(ctx, *core.ViaFrom(ctx).Step)
	if err != nil {
		return
	}
	who, page, id := core.ViaFrom(ctx).Chat.Name, "/audit", step.ActivityID
	if w.session != nil {
		who, page, id = w.session.Name, "/sesi/"+w.session.ID.String(), w.session.ID
	}
	s.Notify(ctx, w.grant.Connection.OwnerID, id, "AI sudah satu jam di langkah yang sama", who+", langkah "+step.Name, page)
}

// The two ways to keep a version of a file of Penpot: the tool file_versions of some
// servers, for a file that the call names, and code that runs in the file that is open.
const (
	versionsTool = "file_versions"
	codeTool     = "execute_code"
)

// restores returns the tool that keeps a version, or "".
func (m *Record) restores() string {
	switch {
	case m.tool(versionsTool) != nil:
		return versionsTool
	case m.tool(codeTool) != nil && (m.tool("penpot_api_info") != nil || m.tool("high_level_overview") != nil):
		return codeTool
	}
	return ""
}

// restore keeps a version of a file before the first change in an activity.
func (s *Service) restore(ctx context.Context, w *worker, m *Record, t *sdk.Tool, st *state, arguments map[string]json.RawMessage) error {
	if !m.RestorePoints || m.restores() == "" || reads(t) || t.Name == versionsTool {
		return nil
	}
	var file string
	_ = json.Unmarshal(arguments["fileId"], &file)
	st.restoring.Lock()
	defer st.restoring.Unlock()
	if st.restored[m.ID.String()+file] {
		return nil
	}
	doing, err := s.Audit.Activity(ctx, *core.ViaFrom(ctx).Activity)
	if err != nil {
		return err
	}
	label := cut("Jentera: "+doing.Purpose, 200)
	tool, input := versionsTool, map[string]any{"action": "create", "fileId": file, "label": label}
	switch {
	case file != "" && m.tool(versionsTool) != nil:
	case t.Name == codeTool:
		quoted, _ := json.Marshal(label)
		tool, input = codeTool, map[string]any{"code": `if (!penpot.currentFile) throw new Error("no file is open in Penpot"); await penpot.currentFile.saveVersion(` + string(quoted) + `); return "saved";`}
	default: // it changes no file, as far as one can tell
		return nil
	}
	going, cancel := context.WithTimeout(ctx, appCall)
	defer cancel()
	result, err := s.send(going, m, w.key, tool, input)
	if err == nil && result.IsError {
		err = errors.New(textOf(result))
	}
	entry := audit.Entry{Action: "mcp.restore_point", MCP: m.ref(), Notable: true, Details: map[string]any{"label": label}}
	if file != "" {
		entry.Details["file"] = cut(file, 100)
	}
	if w.session != nil {
		entry.Session = *w.session
	}
	if err != nil {
		entry.Outcome, entry.Details["error"] = audit.Failed, cut(hide(err.Error()), 300)
	}
	s.Audit.Record(ctx, entry)
	if err != nil {
		return core.Conflict("restore_point_failed", "Jentera keeps a version of the file before your first change, and that failed, so nothing was changed: "+cut(err.Error(), 300)+
			" Open the file in Penpot with the plugin connected, or ask the user; they can turn this off for the MCP server in Jentera")
	}
	st.restored[m.ID.String()+file] = true
	return nil
}

func textOf(result *sdk.CallToolResult) string {
	for _, c := range result.Content {
		if text, ok := c.(*sdk.TextContent); ok {
			return text.Text
		}
	}
	return "The tool failed and did not say why"
}

var (
	secretName = regexp.MustCompile(`(?i)(token|secret|passw(or)?d|passphrase|api[-_]?key|access[-_]?key|private[-_]?key|authorization|credentials?|cookie)$`)
	secretText = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[\w.~+/=-]{8,}|\b(sk|pk|rk|gh[oprsu]|github_pat|glpat|xox[abprs])[-_][\w-]{10,}|\beyJ[\w-]+\.[\w-]+\.[\w-]*|\bAKIA[0-9A-Z]{16}\b|-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`)
	secretPart = regexp.MustCompile(`(?i)([?&"']?[\w-]*(?:token|secret|passw(?:or)?d|api[-_]?key)["']?\s*[=:]\s*["']?)[^\s"'&]{6,}`)
)

const hidden = "[disaring]"

// hide takes out what looks like a secret.
func hide(text string) string {
	return secretPart.ReplaceAllString(secretText.ReplaceAllString(text, hidden), "${1}"+hidden)
}

// shown returns the arguments of a call for the log: without what looks like a secret, and
// cut.
func shown(arguments json.RawMessage) any {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return nil
	}
	var walk func(value any) any
	walk = func(value any) any {
		switch v := value.(type) {
		case string:
			return cut(hide(v), 200)
		case []any:
			list := []any{}
			for _, item := range v[:min(len(v), 20)] {
				list = append(list, walk(item))
			}
			if len(v) > len(list) {
				list = append(list, "…")
			}
			return list
		case map[string]any:
			object := map[string]any{}
			for name, item := range v {
				if text, ok := item.(string); ok && text != "" && secretName.MatchString(name) {
					item = hidden
				}
				object[cut(name, 100)] = walk(item)
			}
			return object
		}
		return value
	}
	value = walk(value)
	if raw, err := json.Marshal(value); err != nil || len(raw) > 2000 {
		return cut(strings.ToValidUTF8(string(raw), ""), 2000)
	}
	return value
}
