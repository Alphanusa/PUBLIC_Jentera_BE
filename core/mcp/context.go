package mcp

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/action"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/role"
	"github.com/alphanusa/public_jentera_be/core/terminal"
)

func encode(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(raw)
}

// chatView is a chat as a model sees it.
type chatView struct {
	ControllerID   uuid.UUID `json:"controller_id"`
	Label          string    `json:"label"`
	Project        *string   `json:"project"`
	WorkFolder     string    `json:"work_folder"` // below the project folder of each server
	Summary        string    `json:"summary,omitempty"`
	ActiveSessions int       `json:"active_sessions"`
	LastActiveAt   time.Time `json:"last_active_at"`

	References []connection.Reference `json:"project_references,omitempty"`
}

func viewChat(row *connection.ChatRecord) chatView {
	return chatView{row.ID, row.Label, row.ProjectName, row.WorkFolder(), row.Summary, row.ActiveSessions, row.LastActiveAt, row.References}
}

// viewOther is viewChat for a list: with only the beginning of the summary, and without the
// references, which all chats of a project share.
func viewOther(row *connection.ChatRecord, max int) chatView {
	v := viewChat(row)
	v.Summary, v.References = action.Cut(v.Summary, max), nil
	return v
}

// roleView is what a chat has to know of its role, and of the skills of its user.
type roleView struct {
	Role   string      `json:"your_role,omitempty"`
	Skills []skillView `json:"your_skills,omitempty"`
	Choose string      `json:"skills_for_agents,omitempty"`
}

// roleOf returns that for a chat, and notes that the chat has it. It takes room in the chat,
// so the chat only gets it when it registers, when it asks, and once after the guide changed:
// an app keeps the instructions of the time when the chat began.
func (s *Server) roleOf(ctx context.Context, c *call, chatID uuid.UUID) (roleView, error) {
	v := roleView{}
	if c.Can(connection.Agent) {
		v.Role = role.Leader
	}
	own, forAgents, err := s.ownSkills(ctx, c)
	if err != nil {
		return v, err
	}
	v.Skills = own
	if forAgents {
		v.Choose = "The user has skills for agents. Before you give out work, see them with get_skills and choose those that the task needs"
	}
	return v, s.Connections.GaveRole(ctx, chatID, role.Version())
}

func (s *Server) addContext() {
	type registerIn struct {
		ControllerID string  `json:"controller_id,omitempty" jsonschema:"to continue a chat that is registered already"`
		Label        string  `json:"label,omitempty" jsonschema:"what this chat is about, e.g. its title; needed without controller_id"`
		ProjectName  string  `json:"project_name,omitempty" jsonschema:"the project or folder this chat belongs to in your app, if any; with controller_id, the project that a chat without one now gets"`
		Summary      *string `json:"summary,omitempty" jsonschema:"what a later chat has to know: the goal, decisions, and paths of documents. Replaces the stored one. No secrets"`
		Purpose      string  `json:"purpose,omitempty" jsonschema:"what you are going to do now, in one short sentence for the user; the same as set_purpose"`
	}
	add(s, tool{name: "register_controller", title: "Register this chat", free: true, about: "Registers this chat, or finds it again by its label and project, and returns its controller_id and its work_folder, which is inside the project_folder of each server. Call it first in every chat, and follow your_role in the answer. With only controller_id it gives you that guide again. Also updates the summary that later chats can read."},
		func(ctx context.Context, c *call, in registerIn) (any, error) {
			if len(in.Label) > 200 || len(in.ProjectName) > 200 || in.Summary != nil && len(*in.Summary) > 20000 {
				return nil, bad("label and project_name may have 200 characters, summary 20000")
			}
			r := connection.Registration{Label: in.Label, Project: in.ProjectName, Summary: in.Summary}
			if in.ControllerID != "" {
				id, err := parseID("controller_id", in.ControllerID)
				if err != nil {
					return nil, err
				}
				r.ID = &id
			}
			chat, err := s.Connections.Register(ctx, c.Grant, r)
			if err != nil {
				return nil, err
			}
			if in.Purpose != "" {
				via := core.Via{Connection: c.Ref(), Chat: &core.Ref{ID: chat.ID, Name: chat.Label}}
				if _, err := s.Audit.Begin(core.WithVia(ctx, via), in.Purpose); err != nil {
					return nil, err
				}
			}
			result := struct {
				chatView
				Access any `json:"access"`
				roleView
			}{chatView: viewChat(chat), Access: c.Connection.Access}
			asks := in.Label == "" && in.ProjectName == "" && in.Summary == nil && in.Purpose == ""
			if in.ControllerID == "" || asks || chat.RoleVersion != role.Version() {
				result.roleView, err = s.roleOf(ctx, c, chat.ID)
			}
			return result, err
		})

	type purposeIn struct {
		controller
		Purpose string `json:"purpose,omitempty" jsonschema:"what you are going to do and what for, in one short sentence of the user's language; the purpose before it is over then"`
		Step    string `json:"step,omitempty" jsonschema:"the part you start now, in a few words, e.g. \"bikin navbar\"; alone it is a next step of the same purpose"`
	}
	add(s, tool{name: "set_purpose", title: "Say what you will do", free: true, about: "Tells the user what you are going to do, before you do it. What you do after it is shown to them under this purpose, and under this step when you give one. Call it again with another purpose when you start something else, or with only a step for the next part."},
		func(ctx context.Context, c *call, in purposeIn) (any, error) {
			if in.Purpose == "" && in.Step == "" {
				return nil, bad("purpose or step is needed")
			}
			if in.Purpose != "" {
				var err error
				if ctx, err = s.Audit.Begin(ctx, in.Purpose); err != nil {
					return nil, err
				}
			}
			doing, err := s.Audit.Latest(ctx, c.chat.ID)
			if err != nil {
				return nil, err
			}
			if doing == nil || !doing.Open() {
				return nil, audit.ErrPurpose
			}
			result := struct {
				Purpose string `json:"purpose"`
				Step    string `json:"step,omitempty"`
				roleView
			}{Purpose: doing.Purpose}
			if in.Step != "" {
				step, err := s.Audit.Step(ctx, doing.ID, in.Step, true)
				if err != nil {
					return nil, err
				}
				result.Step = step.Name
			}
			if c.role != role.Version() {
				result.roleView, err = s.roleOf(ctx, c, c.chat.ID)
			}
			return result, err
		})

	add(s, tool{name: "get_controller", title: "This chat", about: "The stored label, project, and whole summary of a registered chat, this one or an earlier one, and what this connection may do.", reads: true},
		func(ctx context.Context, c *call, _ controller) (any, error) {
			chat, err := s.Connections.Chat(ctx, c.Grant, c.chat.ID)
			if err != nil {
				return nil, err
			}
			result := struct {
				chatView
				Access any    `json:"access"`
				Role   string `json:"your_role,omitempty"`
			}{chatView: viewChat(chat), Access: c.Connection.Access}
			if c.Can(connection.Agent) {
				result.Role = "register_controller with only your controller_id returns the guide of your role"
			}
			return result, nil
		})

	add(s, tool{name: "list_projects", title: "Projects", about: "The projects of the chats of this connection, with the beginning of the summary of each chat. Projects come from the chats and cannot be made here.", reads: true},
		func(ctx context.Context, c *call, _ struct{}) (any, error) {
			chats, err := s.Connections.Chats(ctx, c.Grant)
			if err != nil {
				return nil, err
			}
			type project struct {
				ID    uuid.UUID  `json:"id"`
				Name  string     `json:"name"`
				Chats []chatView `json:"chats"`
			}
			projects := []*project{}
			for i := range chats {
				if chats[i].ProjectID == nil {
					continue
				}
				at := slices.IndexFunc(projects, func(p *project) bool { return p.ID == *chats[i].ProjectID })
				if at < 0 {
					at = len(projects)
					projects = append(projects, &project{ID: *chats[i].ProjectID, Name: *chats[i].ProjectName})
				}
				projects[at].Chats = append(projects[at].Chats, viewOther(&chats[i], 200))
			}
			return map[string]any{"projects": projects}, nil
		})

	add(s, tool{name: "get_work_context", title: "Earlier work", about: "What was done before: the summaries of the chats of the same project (a long one is cut and ends with …; get_controller with its controller_id has all of it), the running and recent sessions with their folders, and recent task lists, with the commits, pull requests, files, and tests that their agents listed. Read it at the start of a chat that continues something.", reads: true},
		func(ctx context.Context, c *call, _ controller) (any, error) {
			chats, err := s.Connections.Chats(ctx, c.Grant)
			if err != nil {
				return nil, err
			}
			mine := slices.IndexFunc(chats, func(chat connection.ChatRecord) bool { return chat.ID == c.chat.ID })
			related := []chatView{}
			filter := terminal.Filter{ChatID: c.chat.ID}
			if mine >= 0 && chats[mine].ProjectID != nil {
				filter = terminal.Filter{ProjectID: *chats[mine].ProjectID}
			}
			for i := range chats {
				if i == mine || filter.ProjectID != uuid.Nil && chats[i].ProjectID != nil && *chats[i].ProjectID == filter.ProjectID {
					related = append(related, viewOther(&chats[i], 1000))
				}
			}
			sessions, err := s.sessions(ctx, c, filter, 20)
			if err != nil {
				return nil, err
			}
			result := map[string]any{"chats": related, "sessions": sessions}
			if result["task_lists"], err = s.recentTasks(ctx, c, filter); err != nil {
				return nil, err
			}
			return result, nil
		})

	type accessIn struct {
		controller
		Kind   string `json:"kind" jsonschema:"server, folder, session, task_list, or mcp"`
		ID     string `json:"id,omitempty" jsonschema:"of the server, session, task list, or MCP server"`
		Server string `json:"server_name,omitempty" jsonschema:"instead of id, for a server that list_servers does not show"`
		MCP    string `json:"mcp_name,omitempty" jsonschema:"instead of id, for an MCP server that list_mcps does not show, e.g. Penpot"`
		Folder string `json:"folder,omitempty" jsonschema:"full path, for kind folder"`
		Reason string `json:"reason" jsonschema:"why you need it, for the user"`
	}
	add(s, tool{name: "request_access", title: "Ask for access", about: "Asks the user to open a server, a folder, an MCP server, or a session or task list of another connection to this connection. The user decides in Jentera; poll get_access_request, or go on with other work."},
		func(ctx context.Context, c *call, in accessIn) (any, error) {
			if in.Reason == "" || len(in.Reason) > 1000 {
				return nil, bad("reason is needed, with at most 1000 characters")
			}
			var object *core.Ref
			var folder *string
			switch in.Kind {
			case connection.KindFolder:
				p, err := connection.CleanPath(in.Folder)
				if err != nil {
					return nil, err
				}
				if _, err := c.Path(p, ""); err == nil {
					return map[string]any{"status": "already_allowed"}, nil
				}
				folder = &p
			case connection.KindServer:
				server, err := s.serverNamed(ctx, in.ID, in.Server)
				if err != nil {
					return nil, err
				}
				if c.Server(server.ID) {
					return map[string]any{"status": "already_allowed", "server_id": server.ID}, nil
				}
				object = &server
			case connection.KindSession, connection.KindTaskList:
				id, err := parseID("id", in.ID)
				if err != nil {
					return nil, err
				}
				if object, err = s.object(ctx, in.Kind, id); err != nil {
					return nil, err
				}
			case connection.KindMCP:
				m, err := s.mcpNamed(ctx, c, in.ID, in.MCP)
				if err != nil {
					return nil, err
				}
				if c.MCP(m.ID) {
					return map[string]any{"status": "already_allowed", "mcp_id": m.ID}, nil
				}
				object = &m
			default:
				return nil, bad("kind must be server, folder, session, task_list, or mcp")
			}
			return s.Connections.RequestAccess(ctx, c.Grant, c.chat, connection.Ask{Kind: in.Kind, Object: object, Folder: folder, Reason: in.Reason})
		})

	type requestIn struct {
		RequestID string `json:"request_id"`
	}
	add(s, tool{name: "get_access_request", title: "Answer to a request", about: "Whether the user has answered a request_access, a request_handover, or the question about an account with ask_first or a tool of an MCP server.", reads: true},
		func(ctx context.Context, c *call, in requestIn) (any, error) {
			id, err := parseID("request_id", in.RequestID)
			if err != nil {
				return nil, err
			}
			request, err := s.Connections.AccessStatus(ctx, c.Grant, id)
			if err == nil {
				request.Arguments = nil // the model wrote them, and they may be long
			}
			return request, err
		})
}

// object returns a session or task list by id. One that does not exist gives the same
// error as one of somebody else elsewhere, so ids cannot be tried.
func (s *Server) object(ctx context.Context, kind string, id uuid.UUID) (*core.Ref, error) {
	if kind == connection.KindSession {
		t, err := s.Terminals.Terminal(ctx, id)
		if err != nil {
			return nil, err
		}
		row := t.Record()
		return &core.Ref{ID: row.ID, Name: row.Name}, nil
	}
	l, err := s.Tasks.Repo.List(ctx, id)
	if err != nil {
		return nil, err
	}
	return &core.Ref{ID: l.ID, Name: l.Title}, nil
}
