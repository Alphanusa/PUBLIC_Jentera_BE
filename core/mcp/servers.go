package mcp

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/server"
)

// serverView is a server as a model sees it.
type serverView struct {
	ID             uuid.UUID `json:"id"`
	Name           string    `json:"name"`
	Description    string    `json:"description"`
	Tags           []string  `json:"tags,omitempty"`
	Platform       string    `json:"platform"`
	Status         string    `json:"status"`
	StatusReason   *string   `json:"status_reason,omitempty"`
	Username       string    `json:"username,omitempty"`
	ProjectFolder  string    `json:"project_folder"`
	HeavyLimit     int       `json:"heavy_limit,omitempty"`
	Sudo           string    `json:"sudo,omitempty"`
	ActiveSessions int       `json:"active_sessions"`
	Agents         any       `json:"ai,omitempty"`
}

func (s *Server) viewServer(ctx context.Context, c *call, v *server.Server, full bool) serverView {
	view := serverView{ID: v.ID, Name: v.Name, Description: v.Description, Tags: v.Tags, Platform: v.Platform, Status: v.Status,
		StatusReason: v.StatusReason, Username: v.Username, ProjectFolder: v.ProjectFolder, HeavyLimit: v.HeavyLimit, Sudo: v.Sudo, ActiveSessions: v.ActiveSessions}
	view.Agents = s.agents(ctx, c, v.ID, full)
	return view
}

// server returns a server that the connection may use.
func (s *Server) server(ctx context.Context, c *call, id string) (*server.Server, error) {
	parsed, err := parseID("server_id", id)
	if err != nil {
		return nil, err
	}
	if !c.Server(parsed) {
		return nil, connection.ErrServer
	}
	return s.Servers.Get(ctx, parsed)
}

// serverNamed finds any server, for asking the user to open it.
func (s *Server) serverNamed(ctx context.Context, id, name string) (core.Ref, error) {
	if id != "" {
		parsed, err := parseID("id", id)
		if err != nil {
			return core.Ref{}, err
		}
		found, err := s.Servers.Name(ctx, parsed)
		return core.Ref{ID: parsed, Name: found}, err
	}
	list, err := s.Servers.List(ctx)
	if err != nil {
		return core.Ref{}, err
	}
	for _, v := range list {
		if strings.EqualFold(v.Name, strings.TrimSpace(name)) {
			return core.Ref{ID: v.ID, Name: v.Name}, nil
		}
	}
	return core.Ref{}, core.ErrNotFound
}

var (
	sudoRefused   = regexp.MustCompile(server.SudoRefused)
	gitHubRefused = regexp.MustCompile(server.GitHubRefused)
)

// gitHubAdvice is how to reach GitHub when a text of programs shows that it refused
// something, and else "".
func gitHubAdvice(text string) string {
	if gitHubRefused.MatchString(text) {
		return server.GitHubAdvice
	}
	return ""
}

// rootAdvice says how a command gets root on a server.
func (s *Server) rootAdvice(v *server.Server) string {
	page := ""
	if s.URL != "" {
		page = s.URL + "/server/" + v.ID.String()
	}
	advice := v.RootAdvice(page)
	if !v.Agent && v.Sudo != "active" {
		advice += " When the user says that it is done, call test_connection, and then get_server for the new state."
	}
	return advice
}

// sudoAdvice is rootAdvice when a text of programs on the server shows that sudo refused
// something, and else "".
func (s *Server) sudoAdvice(ctx context.Context, serverID uuid.UUID, text string) string {
	if !sudoRefused.MatchString(text) {
		return ""
	}
	v, err := s.Servers.Get(ctx, serverID)
	if err != nil {
		return "" // the text itself is what was asked for
	}
	return s.rootAdvice(v)
}

type serverIn struct {
	ServerID string `json:"server_id" jsonschema:"from list_servers"`
}

func (s *Server) addServers() {
	add(s, tool{name: "list_servers", title: "Servers", about: "The servers that this connection may use, with what each is for (description), its status, the folder for your work (project_folder), how many heavy commands may run at once (heavy_limit, none when it is missing), and the AI agents on it. Only the user can add servers.", reads: true},
		func(ctx context.Context, c *call, _ struct{}) (any, error) {
			list, err := s.Servers.List(ctx)
			if err != nil {
				return nil, err
			}
			servers := []serverView{}
			for _, v := range list {
				if c.Server(v.ID) {
					servers = append(servers, s.viewServer(ctx, c, v, false))
				}
			}
			return map[string]any{"servers": servers}, nil
		})

	add(s, tool{name: "get_server", title: "Server", about: "One server with what Jentera found installed there, its AI accounts with their login status, and how a command gets root there (sudo_advice).", reads: true},
		func(ctx context.Context, c *call, in serverIn) (any, error) {
			v, err := s.server(ctx, c, in.ServerID)
			if err != nil {
				return nil, err
			}
			return struct {
				serverView
				SudoAdvice string `json:"sudo_advice"`
				Readiness  any    `json:"readiness"`
			}{s.viewServer(ctx, c, v, true), s.rootAdvice(v), v.Readiness}, nil
		})

	add(s, tool{name: "test_connection", title: "Test the connection", about: "Checks now whether a server answers, and how fast.", reads: true},
		func(ctx context.Context, c *call, in serverIn) (any, error) {
			v, err := s.server(ctx, c, in.ServerID)
			if err != nil {
				return nil, err
			}
			start := time.Now()
			v, err = s.Servers.Check(ctx, v.ID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"server_id": v.ID, "status": v.Status, "milliseconds": time.Since(start).Milliseconds()}, nil
		})
}
