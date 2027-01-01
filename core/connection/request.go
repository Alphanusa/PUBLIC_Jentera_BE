package connection

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
)

// What an AI can ask a person for.
const (
	KindServer   = "server"
	KindFolder   = "folder"
	KindSession  = "session"
	KindTaskList = "task_list"
	KindHandover = "handover" // a session that a user is typing in
	KindAccount  = "account"  // one use of an AI account that has to be asked for
	KindMCP      = "mcp"      // the use of an MCP server of the hub
	KindMCPCall  = "mcp_call" // one call of a tool there, just as the person sees it
	// KindMCPPause is to go on with an MCP server, after going around in circles or after
	// as many calls as the person set.
	KindMCPPause = "mcp_pause"
	KindRepo     = "repo" // the use of a repo by git
)

const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusDenied   = "denied"
	// StatusUsed is after the one use that a person allowed.
	StatusUsed = "used"
	// StatusWithdrawn is when the answer does not matter any more.
	StatusWithdrawn = "withdrawn"
)

// keepApproval is how long a person's yes to one use waits for that use.
const keepApproval = 24 * time.Hour

// maxPending is per connection, so a loop cannot bury the real requests.
const maxPending = 20

// AccessRequest is a request as the API shows it.
type AccessRequest struct {
	ID         uuid.UUID  `json:"id"`
	Connection core.Ref   `json:"connection"`
	Chat       *core.Ref  `json:"chat"`
	Kind       string     `json:"kind"`
	Server     *core.Ref  `json:"server"`
	Folder     *string    `json:"folder"`
	Repo       *string    `json:"repo"`
	Session    *core.Ref  `json:"session"` // also the one of the agent that asks for a tool
	TaskList   *core.Ref  `json:"task_list"`
	Account    *core.Ref  `json:"account"`
	Task       *core.Ref  `json:"task"` // that wants to use the account
	MCP        *core.Ref  `json:"mcp"`
	Tool       *string    `json:"tool"`
	Arguments  *string    `json:"arguments"` // of the tool, as JSON, until the call was made
	Purpose    *string    `json:"purpose"`   // what the AI was doing, in its own words
	Step       *string    `json:"step"`
	Reason     string     `json:"reason"`
	Status     string     `json:"status"`
	DecidedBy  *core.Ref  `json:"decided_by"`
	DecidedAt  *time.Time `json:"decided_at"`
	CreatedAt  time.Time  `json:"created_at"`
}

func viewAccess(r *AccessRecord) *AccessRequest {
	v := &AccessRequest{ID: r.ID, Connection: core.Ref{ID: r.ConnectionID, Name: r.ConnectionLabel}, Chat: core.RefOf(r.ChatID, r.ChatLabel), Kind: r.Kind,
		Folder: r.Folder, Repo: r.Repo, Reason: r.Reason, Status: r.Status, DecidedBy: core.RefOf(r.DecidedByID, r.DecidedByName), DecidedAt: r.DecidedAt, CreatedAt: r.CreatedAt,
		Server: core.RefOf(r.ServerID, r.ServerName), Task: core.RefOf(r.TaskID, r.TaskTitle), Purpose: r.Purpose, Step: r.StepName,
		Tool: r.Tool, Arguments: r.Arguments, Session: core.RefOf(r.SessionID, r.SessionName)}
	object := core.RefOf(r.ObjectID, r.ObjectName)
	switch r.Kind {
	case KindServer:
		v.Server = object
	case KindSession, KindHandover:
		v.Session = object
	case KindTaskList:
		v.TaskList = object
	case KindAccount:
		v.Account = object
	case KindMCP, KindMCPCall, KindMCPPause:
		v.MCP = object
	}
	return v
}

func same[T comparable](a, b *T) bool { return a == b || a != nil && b != nil && *a == *b }

// Ask is what an AI asks for.
type Ask struct {
	Kind      string
	Object    *core.Ref
	Folder    *string
	Repo      *string
	Server    *core.Ref // where it wants to use an account, or a repo
	Task      *core.Ref // for which it does
	Tool      *string   // of an MCP server
	Arguments *string
	Session   *core.Ref // of an agent that asks for itself
	Reason    string
}

func (a Ask) record(connectionID uuid.UUID, chat *core.Ref) *AccessRecord {
	row := &AccessRecord{ID: core.NewID(), ConnectionID: connectionID, Kind: a.Kind, Folder: a.Folder, Repo: a.Repo, Tool: a.Tool, Arguments: a.Arguments, Reason: a.Reason, Status: StatusPending, CreatedAt: time.Now()}
	if chat != nil {
		row.ChatID = &chat.ID
	}
	if a.Object != nil {
		row.ObjectID, row.ObjectName = &a.Object.ID, &a.Object.Name
	}
	if a.Server != nil {
		row.ServerID, row.ServerName = &a.Server.ID, &a.Server.Name
	}
	if a.Task != nil {
		row.TaskID, row.TaskTitle = &a.Task.ID, &a.Task.Name
	}
	if a.Session != nil {
		row.SessionID, row.SessionName = &a.Session.ID, &a.Session.Name
	}
	return row
}

func (r *AccessRecord) asks(other *AccessRecord) bool {
	return r.Kind == other.Kind && same(r.ObjectID, other.ObjectID) && same(r.Folder, other.Folder) && same(r.Repo, other.Repo) && same(r.ChatID, other.ChatID) &&
		same(r.ServerID, other.ServerID) && same(r.TaskID, other.TaskID) &&
		same(r.Tool, other.Tool) && same(r.Arguments, other.Arguments) && same(r.SessionID, other.SessionID)
}

// RequestAccess asks the owner of the connection for more. The same request twice is
// one. The caller has checked that the object exists.
func (s *Service) RequestAccess(ctx context.Context, g *Grant, chat *core.Ref, ask Ask) (*AccessRequest, error) {
	open, err := s.repo.PendingAccess(ctx, &g.Connection.OwnerID)
	if err != nil {
		return nil, err
	}
	row := ask.record(g.Connection.ID, chat)
	via := core.ViaFrom(ctx)
	row.ActivityID, row.StepID = via.Activity, via.Step
	mine := 0
	for i := range open {
		if open[i].ConnectionID != g.Connection.ID {
			continue
		}
		mine++
		if open[i].asks(row) {
			return viewAccess(&open[i]), nil
		}
	}
	if mine >= maxPending {
		return nil, core.Conflict("too_many_requests", "Terlalu banyak permintaan akses yang belum dijawab user")
	}
	if err := s.repo.CreateAccess(ctx, row); err != nil {
		return nil, err
	}
	details := row.details()
	details["reason"] = ask.Reason
	s.audit.Record(ctx, audit.Entry{Action: "access.request", Details: details})
	s.changed("access_request.updated", row.ID)
	if row, err = s.repo.FindAccess(ctx, row.ID); err != nil {
		return nil, err
	}
	request := viewAccess(row)
	if s.asked != nil {
		s.asked(ctx, row.OwnerID, request)
	}
	return request, nil
}

func (r *AccessRecord) details() map[string]any {
	details := map[string]any{"kind": r.Kind}
	if object := core.RefOf(r.ObjectID, r.ObjectName); object != nil {
		details["object"] = object
	}
	if r.Folder != nil {
		details["folder"] = *r.Folder
	}
	if r.Repo != nil {
		details["repo"] = *r.Repo
	}
	if server := core.RefOf(r.ServerID, r.ServerName); server != nil {
		details["server"] = server
	}
	if task := core.RefOf(r.TaskID, r.TaskTitle); task != nil {
		details["task"] = task
	}
	if r.Tool != nil {
		details["tool"] = *r.Tool
	}
	return details
}

// Use uses up the approval for one use of an account, or returns uuid.Nil without one.
func (s *Service) Use(ctx context.Context, g *Grant, chat *core.Ref, ask Ask) (uuid.UUID, error) {
	for {
		row, err := s.repo.ApprovedAccess(ctx, ask.record(g.Connection.ID, chat), time.Now().Add(-keepApproval))
		if errors.Is(err, core.ErrNotFound) {
			return uuid.Nil, nil
		}
		if err != nil {
			return uuid.Nil, err
		}
		// Another call may have taken it since.
		if ok, err := s.repo.MoveAccess(ctx, row.ID, StatusApproved, StatusUsed); ok || err != nil {
			return row.ID, err
		}
	}
}

// Take uses up the approval of a request that is known by its id, and reports whether it
// was still there.
func (s *Service) Take(ctx context.Context, id uuid.UUID) (bool, error) {
	return s.repo.MoveAccess(ctx, id, StatusApproved, StatusUsed)
}

// Unused gives an approval back that Use took, when nothing came of the use.
func (s *Service) Unused(ctx context.Context, id uuid.UUID) error {
	_, err := s.repo.MoveAccess(ctx, id, StatusUsed, StatusApproved)
	return err
}

// Withdraw takes back a request whose answer does not matter any more.
func (s *Service) Withdraw(ctx context.Context, id uuid.UUID) error {
	ok, err := s.repo.MoveAccess(ctx, id, StatusPending, StatusWithdrawn)
	if ok {
		s.changed("access_request.updated", id)
	}
	return err
}

// WithdrawSession takes back what an agent asked for whose session is over.
func (s *Service) WithdrawSession(ctx context.Context, sessionID uuid.UUID) error {
	rows, err := s.repo.PendingAccess(ctx, nil)
	if err != nil {
		return err
	}
	for i := range rows {
		if same(rows[i].SessionID, &sessionID) {
			err = errors.Join(err, s.Withdraw(ctx, rows[i].ID))
		}
	}
	return err
}

// AccessStatus returns a request of the connection.
func (s *Service) AccessStatus(ctx context.Context, g *Grant, id uuid.UUID) (*AccessRequest, error) {
	row, err := s.repo.FindAccess(ctx, id)
	if err != nil {
		return nil, err
	}
	if row.ConnectionID != g.Connection.ID {
		return nil, core.ErrNotFound
	}
	return viewAccess(row), nil
}

// AccessRequests returns the open requests that the viewer may answer.
func (s *Service) AccessRequests(ctx context.Context, viewer Viewer) ([]*AccessRequest, error) {
	rows, err := s.repo.PendingAccess(ctx, viewer.owner())
	list := make([]*AccessRequest, len(rows))
	for i := range rows {
		list[i] = viewAccess(&rows[i])
	}
	return list, err
}

// Decide answers a request in the name of the user in ctx. With forChat, a tool of an MCP
// server is allowed whatever it gets, to the chat that asks and to all its agents.
func (s *Service) Decide(ctx context.Context, viewer Viewer, id uuid.UUID, approve, forChat bool) (*AccessRequest, error) {
	row, err := s.repo.FindAccess(ctx, id)
	if err != nil {
		return nil, err
	}
	if !viewer.Admin && row.OwnerID != viewer.ID {
		return nil, core.ErrNotFound
	}
	if row.Status != StatusPending {
		return nil, decided(row)
	}
	actor, now := core.Actor(ctx), time.Now()
	row.Status, row.DecidedByID, row.DecidedByName, row.DecidedAt = StatusDenied, &actor.ID, &actor.Name, &now
	action, outcome := "access.deny", audit.Denied
	if !approve {
		row.Arguments = nil // nobody needs them any more
	} else {
		row.Status, action, outcome = StatusApproved, "access.approve", audit.Success
		row.ForChat = forChat && row.Kind == KindMCPCall && row.ChatID != nil
		if row.Kind == KindHandover {
			// First, because it can fail: the session may be over.
			if row.ChatID == nil {
				return nil, core.NewError(http.StatusBadRequest, "chat_missing", "Permintaan ini tidak menyebut chat")
			}
			if err := s.handover(ctx, *row.ObjectID, *row.ChatID); err != nil {
				return nil, err
			}
		}
	}
	ok, err := s.repo.DecideAccess(ctx, row)
	if err != nil {
		return nil, err
	}
	if !ok {
		if row, err = s.repo.FindAccess(ctx, id); err != nil {
			return nil, err
		}
		return nil, decided(row)
	}
	if s.answered != nil && row.Kind == KindMCPPause {
		if err := s.answered(ctx, viewAccess(row)); err != nil {
			return nil, err
		}
	}
	if approve && slices.Contains([]string{KindServer, KindFolder, KindMCP, KindRepo}, row.Kind) {
		err := s.repo.Extend(ctx, row.ConnectionID, func(a *Access) {
			if row.Kind == KindServer && !a.AllServers && !slices.Contains(a.ServerIDs, *row.ObjectID) {
				a.ServerIDs = append(a.ServerIDs, *row.ObjectID)
			}
			// Without folders the connection may use every folder already.
			if row.Kind == KindFolder && len(a.Folders) > 0 && !slices.Contains(a.Folders, *row.Folder) {
				a.Folders = append(a.Folders, *row.Folder)
			}
			if row.Kind == KindMCP && !a.AllMCPs && !slices.Contains(a.MCPIDs, *row.ObjectID) {
				a.MCPIDs = append(a.MCPIDs, *row.ObjectID)
			}
			if row.Kind == KindRepo && !a.AllRepos && !a.hasRepo(*row.Repo) {
				a.Repos = append(a.Repos, *row.Repo)
			}
		})
		if err != nil {
			return nil, err
		}
		s.changed("connection.updated", row.ConnectionID)
	}
	details := row.details()
	details["connection"] = core.Ref{ID: row.ConnectionID, Name: row.ConnectionLabel}
	if row.ForChat {
		details["for_chat"] = true
	}
	s.audit.Record(ctx, audit.Entry{Action: action, Outcome: outcome, Details: details, Activity: row.ActivityID, Step: row.StepID})
	s.changed("access_request.updated", id)
	if row.ForChat {
		// Other agents of the chat may be waiting for the same tool already.
		waiting, err := s.repo.PendingAccess(ctx, &row.OwnerID)
		if err != nil {
			return nil, err
		}
		for _, other := range waiting {
			if other.Kind == KindMCPCall && same(other.ChatID, row.ChatID) && same(other.ObjectID, row.ObjectID) && same(other.Tool, row.Tool) {
				if _, err := s.Decide(ctx, viewer, other.ID, true, false); err != nil && core.ErrorCode(err) != "already_decided" {
					return nil, err
				}
			}
		}
	}
	return viewAccess(row), nil
}

// AllowedInChat reports whether a person allowed a tool of an MCP server for a whole chat.
func (s *Service) AllowedInChat(ctx context.Context, chat *core.Ref, mcpID uuid.UUID, tool string) (bool, error) {
	if chat == nil {
		return false, nil
	}
	return s.repo.AllowedInChat(ctx, chat.ID, mcpID, tool)
}

// AskAgain ends what AllowedInChat reports for an MCP server.
func (s *Service) AskAgain(ctx context.Context, mcpID uuid.UUID) error {
	return s.repo.AskAgain(ctx, mcpID)
}

func decided(row *AccessRecord) error {
	e := core.Conflict("already_decided", "Permintaan ini sudah dijawab")
	e.Data = viewAccess(row)
	return e
}

// Granted reports whether a person opened a session or task list to the connection.
func (s *Service) Granted(ctx context.Context, g *Grant, kind string, id uuid.UUID) (bool, error) {
	ids, err := s.repo.Granted(ctx, g.Connection.ID, kind)
	return slices.Contains(ids, id), err
}

// GrantedIDs returns every session or task list that a person opened to the connection.
func (s *Service) GrantedIDs(ctx context.Context, g *Grant, kind string) ([]uuid.UUID, error) {
	return s.repo.Granted(ctx, g.Connection.ID, kind)
}
