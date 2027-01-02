package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/task"
	"github.com/alphanusa/public_jentera_be/core/wake"
)

// A chat hears of its work in three ways, all from package wake. wait_for_work answers
// within maxWait. For an app that knows MCP Tasks, as Claude does, that tool becomes a task,
// which the app follows by itself with tasks/get. An app that knows MCP Events, as ChatGPT
// does, subscribes the chat, and gets a webhook.
//
// https://modelcontextprotocol.io/extensions/tasks/overview
// https://modelcontextprotocol.io/extensions/events/overview
// https://developers.openai.com/plugins/build/mcp-events
const (
	tasksExtension  = "io.modelcontextprotocol/tasks"
	eventsExtension = "io.modelcontextprotocol/events"
	tasksSince      = "2026-07-28" // the first protocol version with tasks
	waitTool        = "wait_for_work"
	pollEvery       = 10 * time.Second
	settle          = 300 * time.Millisecond
)

// JSON-RPC errors of MCP Events. The first has the number of OpenAI's guide: only ChatGPT
// sends subscriptions so far. The extension itself says -32027.
const (
	codeCallback  = -32015
	codeNotFound  = -32023
	codeForbidden = -32024
)

// events reports whether apps can subscribe. Those of a Local workspace run on the same
// computer and have no address.
func (s *Server) events() bool { return s.URL != "" }

// request is what every request to the server knows of its app.
type request interface {
	GetExtra() *sdk.RequestExtra
	ClientInfo() *sdk.Implementation
	ClientCapabilities() *sdk.ClientCapabilities
	ProtocolVersion() string
}

type (
	requestKey struct{} // of the request, for the handlers of custom methods
	handoffKey struct{} // of a handoff, for a call that may become a task
)

// handoff takes the task that a call became.
type handoff struct{ task *taskResult }

// taskResult is a task of MCP Tasks. Its state is in package wake, under its id, so there
// is nothing to store.
type taskResult struct {
	sdk.ResultBase
	ResultType     string    `json:"resultType"`
	TaskID         string    `json:"taskId"`
	Status         string    `json:"status"`
	StatusMessage  string    `json:"statusMessage,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
	LastUpdatedAt  time.Time `json:"lastUpdatedAt"`
	TTLMs          *int64    `json:"ttlMs"`
	PollIntervalMs int64     `json:"pollIntervalMs"`
	Result         any       `json:"result,omitempty"`
}

// A wait is named after its chat and has the time in its id: "<chat>.<uuid v7>".
func newWait(chat uuid.UUID) string { return chat.String() + "." + core.NewID().String() }

func parseWait(name string) (chat uuid.UUID, began time.Time, ok bool) {
	left, right, _ := strings.Cut(name, ".")
	chat, err := uuid.Parse(left)
	id, err2 := uuid.Parse(right)
	if err != nil || err2 != nil || id.Version() != 7 || name != chat.String()+"."+id.String() {
		return chat, began, false
	}
	return chat, time.Unix(id.Time().UnixTime()).UTC(), true
}

func asTask(wait, kind, status, message string) *taskResult {
	_, began, _ := parseWait(wait)
	return &taskResult{ResultType: kind, TaskID: wait, Status: status, StatusMessage: message, CreatedAt: began, LastUpdatedAt: time.Now().UTC(), PollIntervalMs: pollEvery.Milliseconds()}
}

// work is what wait_for_work answers.
type work struct {
	Ready   []wake.Data `json:"ready"`
	Running int         `json:"still_running"`
	Next    string      `json:"what_next"`
}

func (w *work) over() bool { return len(w.Ready) > 0 || w.Running == 0 }

func (w *work) message() string { return fmt.Sprintf("%d still running", w.Running) }

// whatNext tells what a notice asks of the chat.
func whatNext(n *wake.Notice) string {
	switch n.About {
	case wake.Agent:
		return next[n.Status]
	case wake.TaskList:
		return "All tasks are over. Read the results with get_task, and tell the user or go on with the work."
	}
	switch n.Status {
	case task.Review:
		return "The agent is ready. Read get_task, look at the work yourself, and call record_task_update with passed. The tasks after it wait for that."
	case task.Failed:
		return "Read get_task for the reason. Then use retry_task, change the plan, or ask the user."
	case task.WaitingLogin:
		return "The AI account has to log in. Use request_login and give the user its link. The task goes on by itself afterwards."
	}
	return "The task waits for an answer, or its account hit a limit: see error in get_task. Read its question with read_output, and answer with send_keys only what is within the task; else ask the user."
}

// running counts what the chat started and what goes on without it.
func (s *Server) running(ctx context.Context, chat uuid.UUID) (int, error) {
	active, count := true, 0
	lists, err := s.Tasks.Repo.Lists(ctx, task.Filter{ChatID: chat, Active: &active}, 100)
	if err != nil {
		return 0, err
	}
	var ids []uuid.UUID
	for _, l := range lists {
		if l.Status != task.Paused || l.Held { // else only the chat itself can go on with it
			ids = append(ids, l.ID)
		}
	}
	tasks, err := s.Tasks.Repo.Tasks(ctx, ids)
	if err != nil {
		return 0, err
	}
	for i := range tasks {
		if tasks[i].Moves() {
			count++
		}
	}
	runs, err := s.AI.OfChat(ctx, chat)
	for _, r := range runs {
		if r.TaskID == nil && r.State != ai.Idle {
			count++
		}
	}
	return count, err
}

// afterWait tells the chat what to do after a wait. ChatGPT takes the event work.ready, but
// does not always run the chat then. So a chat that has to go on by itself plans a check.
func afterWait(ready, running int) string {
	switch {
	case ready == 0 && running == 0:
		return "Nothing that this chat started is running, and nothing new is ready. list_tasks and list_sessions show what there is."
	case ready == 0:
		return "Nothing is ready yet. Do not call this or another tool again and again to wait: each call uses up the limit of this chat. The work goes on, and Jentera tells the user when something is ready. " +
			"If your app can run a task later in this chat, as ChatGPT can with a scheduled task, plan one check now, unless one is planned already. It runs once and in this same chat, at the time you expect the work to be done, and 15 minutes from now at the earliest. Its instruction is to call wait_for_work with this controller_id, written out, and to go on with the work. When nothing is ready at a check, plan the next one twice as far away. Do this also when this chat is subscribed to work.ready: the event does not always wake it. " +
			"Then tell the user what is running and when you look again, and end your turn. The next call returns what became ready."
	case running > 0:
		return "Do what each asks of you, then call this once more for the rest."
	}
	return "Do what each asks of you. Nothing else is running."
}

// work returns what is ready for a chat.
func (s *Server) work(ctx context.Context, chat uuid.UUID, wait string) (*work, error) {
	if err := s.Emergency.Check(); err != nil {
		return nil, err
	}
	_, began, _ := parseWait(wait)
	var running int
	var notices []wake.Notice
	for last := false; ; last = true {
		var err error
		if running, err = s.running(ctx, chat); err != nil {
			return nil, err
		}
		notices, err = s.Wake.Take(ctx, chat, wait, began)
		if err != nil {
			return nil, err
		}
		if running > 0 || len(notices) > 0 || last {
			break
		}
		// What ended just now is no longer running, and its notice comes a moment later.
		select {
		case <-time.After(settle):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	w, again := &work{Ready: []wake.Data{}, Running: running}, false
	for i := range notices {
		again = again || notices[i].Again
		w.Ready = append(w.Ready, notices[i].Data(whatNext(&notices[i])))
	}
	w.Next = afterWait(len(w.Ready), running)
	if again {
		w.Next += " You got those with told_before once already, and did nothing after that, so the answer may have been lost. Leave out what you dealt with."
	}
	// ChatGPT pauses the subscription by itself, often after one event.
	lapsed, err := s.Wake.Repo.Lapsed(ctx, chat, time.Now())
	if err != nil {
		return nil, err
	}
	if lapsed {
		w.Next += " The subscription of this chat to work.ready is off: your app ended it, or it expired. So the event does not wake this chat now. When work goes on after your turn, turn the subscription on again before you end your turn, and tell the user if you cannot."
	}
	return w, nil
}

func (s *Server) addWake() {
	s.sdk.AddReceivingMiddleware(s.extend)

	add(s, tool{name: waitTool, title: "Wait for work", about: "Waits until something that this chat started is ready for it: an agent of start_agent ended its turn, failed, or asks something, a task needs you, or a task list is over. Returns each of these with what it asks of you, also when it became ready while this chat was away. " +
		"In an app that supports MCP tasks this runs in the background until then, so call it once after you started work and do something else or end your turn. In other apps it returns after 20 seconds at most: when nothing is ready by then, do what what_next says and end your turn instead of calling it again.", reads: true},
		func(ctx context.Context, c *call, _ controller) (any, error) {
			chat, name := c.chat.ID, newWait(c.chat.ID)
			waiting, cancel := context.WithTimeout(ctx, maxWait)
			defer cancel()
			for {
				changed := s.Wake.Changed()
				w, err := s.work(ctx, chat, name)
				if err != nil || w.over() {
					return w, err
				}
				if h, ok := ctx.Value(handoffKey{}).(*handoff); ok {
					h.task = asTask(name, "task", "working", w.message())
					return w, nil
				}
				select {
				case <-changed:
				case <-waiting.Done():
					return w, ctx.Err()
				}
			}
		})

	custom(s, "tasks/get", func(ctx context.Context, g *connection.Grant, in *taskParams) (sdk.Result, error) {
		chat, err := s.waitOf(ctx, g, in)
		if err != nil {
			return nil, err
		}
		w, err := s.work(ctx, chat, in.TaskID)
		if core.ErrorCode(err) == "ai_stopped" {
			return asTask(in.TaskID, "complete", "working", "The user stopped all AI"), nil
		}
		if err != nil {
			return nil, err
		}
		if !w.over() {
			return asTask(in.TaskID, "complete", "working", w.message()), nil
		}
		t := asTask(in.TaskID, "complete", "completed", "")
		t.Result = &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: encode(w)}}, StructuredContent: w}
		return t, nil
	})
	// Ending the wait does not end the work: cancel_tasks and close_session do that.
	acknowledge := func(ctx context.Context, g *connection.Grant, in *taskParams) (sdk.Result, error) {
		_, err := s.waitOf(ctx, g, in)
		return done(), err
	}
	custom(s, "tasks/cancel", acknowledge)
	custom(s, "tasks/update", acknowledge) // never asked for

	if !s.events() {
		return
	}
	custom(s, "events/list", func(context.Context, *connection.Grant, *listParams) (sdk.Result, error) {
		return &eventList{ResultType: "complete", Events: []json.RawMessage{json.RawMessage(workReady)}}, nil
	})
	custom(s, "events/subscribe", func(ctx context.Context, g *connection.Grant, in *eventParams) (sdk.Result, error) {
		chat, err := s.chatOf(ctx, g, in)
		if err != nil {
			return nil, err
		}
		if in.Delivery.Mode != "" && in.Delivery.Mode != "webhook" {
			return nil, wrong("delivery.mode must be webhook")
		}
		ttl := wake.DefaultTTL()
		if in.TTL != nil {
			var asked *float64
			if json.Unmarshal(in.TTL, &asked) != nil {
				return nil, wrong("ttlMs must be a number or null")
			}
			if ttl = nil; asked != nil {
				ttl = wake.TTL(time.Duration(min(max(*asked, 0), 1e12)) * time.Millisecond)
			}
		}
		sub, err := s.Wake.Subscribe(ctx, g.Connection.ID, chat, in.Delivery.URL, in.Delivery.Secret, ttl)
		var callback *wake.CallbackError
		switch {
		case errors.As(err, &callback):
			data, _ := json.Marshal(map[string]string{"reason": callback.Reason})
			return nil, &jsonrpc.Error{Code: codeCallback, Message: "CallbackEndpointError", Data: data}
		case errors.Is(err, wake.ErrURL), errors.Is(err, wake.ErrSecret):
			return nil, wrong(err.Error())
		case err != nil:
			return nil, err
		}
		result := &subscribed{ResultType: "complete", ID: sub.ID, RefreshBefore: sub.ExpiresAt}
		result.Status.Active, result.Status.LastDeliveryAt, result.Status.LastError = true, sub.DeliveredAt, sub.LastError
		return result, nil
	})
	custom(s, "events/unsubscribe", func(ctx context.Context, g *connection.Grant, in *eventParams) (sdk.Result, error) {
		chat, err := s.chatOf(ctx, g, in)
		if err != nil {
			return nil, err
		}
		// Ending one that is gone is no error, as OpenAI's guide says.
		if err := s.Wake.Unsubscribe(ctx, g.Connection.ID, chat, in.Delivery.URL); err != nil && !errors.Is(err, core.ErrNotFound) {
			return nil, err
		}
		return done(), nil
	})
}

// extend lets a call become a task, and names the events among what the server can do.
func (s *Server) extend(following sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		from, ok := req.(request)
		if !ok {
			return following(ctx, method, req)
		}
		ctx = context.WithValue(ctx, requestKey{}, from)
		switch method {
		case "initialize", "server/discover":
			res, err := following(ctx, method, req)
			if err != nil || !s.events() {
				return res, err
			}
			return &withEvents{res, method == "server/discover"}, nil
		case "tools/call":
			can := from.ClientCapabilities()
			if can == nil || from.ProtocolVersion() < tasksSince {
				break
			}
			if _, ok := can.Extensions[tasksExtension]; !ok {
				break
			}
			h := &handoff{}
			res, err := following(context.WithValue(ctx, handoffKey{}, h), method, req)
			if err == nil && h.task != nil {
				return h.task, nil
			}
			return res, err
		}
		return following(ctx, method, req)
	}
}

// withEvents adds capabilities.events, which ChatGPT looks for and the SDK does not know.
type withEvents struct {
	sdk.Result
	discover bool
}

func (w *withEvents) MarshalJSON() ([]byte, error) {
	raw, err := json.Marshal(w.Result)
	if err != nil {
		return nil, err
	}
	var all, can map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(all["capabilities"], &can); err != nil {
		return nil, err
	}
	can["events"] = json.RawMessage("{}")
	if all["capabilities"], err = json.Marshal(can); err != nil {
		return nil, err
	}
	if w.discover { // the SDK sets it on its own types only
		all["resultType"] = json.RawMessage(`"complete"`)
	}
	return json.Marshal(all)
}

type taskParams struct {
	sdk.ParamsBase
	TaskID string `json:"taskId"`
}

type listParams struct{ sdk.ParamsBase }

type eventParams struct {
	sdk.ParamsBase
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Delivery  struct {
		Mode   string `json:"mode"`
		URL    string `json:"url"`
		Secret string `json:"secret"`
	} `json:"delivery"`
	TTL json.RawMessage `json:"ttlMs"` // null is another thing than nothing
}

type eventList struct {
	sdk.ResultBase
	ResultType string            `json:"resultType"`
	Events     []json.RawMessage `json:"events"`
}

type subscribed struct {
	sdk.ResultBase
	ResultType    string     `json:"resultType"`
	ID            string     `json:"id"`
	RefreshBefore *time.Time `json:"refreshBefore"`
	Cursor        *string    `json:"cursor"` // always null: what was missed comes from wait_for_work
	Truncated     bool       `json:"truncated"`
	Status        struct {
		Active         bool       `json:"active"`
		LastDeliveryAt *time.Time `json:"lastDeliveryAt"`
		LastError      *string    `json:"lastError"`
	} `json:"deliveryStatus"`
}

type empty struct {
	sdk.ResultBase
	ResultType string `json:"resultType"`
}

func done() sdk.Result { return &empty{ResultType: "complete"} }

// workReady describes the event to apps and their models.
const workReady = `{
	"name": "` + wake.Event + `",
	"description": "Work that one chat started in Jentera is ready for that chat: an agent ended its turn, failed, or asks something, a task needs a look or an answer, or a whole task list is over. Subscribe once per chat, best before the work starts, with the controller_id that register_controller returned in this chat. When the event arrives, call wait_for_work with the controller_id, do what each result asks, and go on with the work of the chat. This is not for one event: more follow while the chat has work, so keep the subscription active after an event, and end or pause it only when the user asks.",
	"delivery": ["webhook"],
	"inputSchema": {
		"type": "object",
		"properties": {"controller_id": {"type": "string", "format": "uuid", "description": "from register_controller; the chat whose work to follow"}},
		"required": ["controller_id"],
		"additionalProperties": false
	},
	"payloadSchema": {
		"type": "object",
		"properties": {
			"controller_id": {"type": "string", "format": "uuid"},
			"about": {"type": "string", "enum": ["task_list", "task", "agent"]},
			"status": {"type": "string", "description": "of the task list, task, or agent"},
			"title": {"type": "string"},
			"task_list_id": {"type": "string", "format": "uuid"},
			"task_id": {"type": "string", "format": "uuid"},
			"session_id": {"type": "string", "format": "uuid"},
			"what_next": {"type": "string"}
		},
		"required": ["controller_id", "about", "status", "title", "what_next"]
	}
}`

func wrong(message string) error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: message}
}

// custom registers a method of an extension, for a connection that may use Jentera now.
func custom[T any, P interface {
	*T
	sdk.Params
}](s *Server, method string, run func(ctx context.Context, g *connection.Grant, in P) (sdk.Result, error)) {
	err := sdk.AddReceivingCustomMethod(s.sdk, method, func(ctx context.Context, _ *sdk.ServerSession, in P) (sdk.Result, error) {
		if in == nil {
			in = new(T)
		}
		g, err := s.grant(ctx, ctx.Value(requestKey{}).(request))
		if err == nil {
			err = g.Active()
		}
		var res sdk.Result
		if err == nil {
			res, err = run(ctx, g, in)
		}
		if err == nil {
			return res, nil
		}
		slog.Warn("A request of an app was refused", "method", method, "error", err)
		var known *jsonrpc.Error
		var refused *core.APIError
		switch {
		case errors.As(err, &known):
			return nil, known
		case errors.As(err, &refused):
			return nil, &jsonrpc.Error{Code: codeForbidden, Message: refused.Message + " (" + refused.Code + ")"}
		}
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: forModel(method, err).Error()}
	})
	if err != nil {
		panic(err) // a standard method
	}
}

// waitOf returns the chat of a wait, if it belongs to the connection.
func (s *Server) waitOf(ctx context.Context, g *connection.Grant, in *taskParams) (uuid.UUID, error) {
	chat, _, ok := parseWait(in.TaskID)
	if ok {
		_, err := s.Connections.Chat(ctx, g, chat)
		if !errors.Is(err, core.ErrNotFound) {
			return chat, err
		}
	}
	return chat, wrong("unknown task")
}

// chatOf returns the chat that a subscription is about, if it belongs to the connection.
func (s *Server) chatOf(ctx context.Context, g *connection.Grant, in *eventParams) (uuid.UUID, error) {
	if in.Name != wake.Event {
		return uuid.Nil, &jsonrpc.Error{Code: codeNotFound, Message: "there is only the event " + wake.Event, Data: json.RawMessage(`{"kind":"event"}`)}
	}
	var arguments map[string]string
	id, err := uuid.Nil, json.Unmarshal(in.Arguments, &arguments)
	if err == nil {
		id, err = uuid.Parse(arguments["controller_id"])
	}
	if err != nil || len(arguments) != 1 {
		return id, wrong("arguments must have controller_id, from register_controller, and nothing else")
	}
	_, err = s.Connections.Chat(ctx, g, id)
	if errors.Is(err, core.ErrNotFound) {
		return id, &jsonrpc.Error{Code: codeForbidden, Message: "controller_id is not a chat of this connection. Call register_controller first"}
	}
	return id, err
}
