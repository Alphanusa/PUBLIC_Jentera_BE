package mcp

import (
	"context"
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
	Environment    string    `json:"environment,omitempty"`
	Tags           []string  `json:"tags,omitempty"`
	Platform       string    `json:"platform"`
	Status         string    `json:"status"`
	StatusReason   *string   `json:"status_reason,omitempty"`
	Username       string    `json:"username,omitempty"`
	ProjectFolder  string    `json:"project_folder"`
	Sudo           string    `json:"sudo,omitempty"`
	ActiveSessions int       `json:"active_sessions"`
	Agents         any       `json:"ai,omitempty"`
}

func (s *Server) viewServer(ctx context.Context, c *call, v *server.Server, full bool) serverView {
	view := serverView{ID: v.ID, Name: v.Name, Description: v.Description, Environment: v.Environment, Tags: v.Tags, Platform: v.Platform, Status: v.Status,
		StatusReason: v.StatusReason, Username: v.Username, ProjectFolder: v.ProjectFolder, Sudo: v.Sudo, ActiveSessions: v.ActiveSessions}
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

type serverIn struct {
	ServerID string `json:"server_id" jsonschema:"from list_servers"`
}

func (s *Server) addServers() {
	add(s, tool{name: "list_servers", title: "Servers", about: "The servers that this connection may use, with what each is for (description), its status, the folder for your work (project_folder), and the AI agents on it. Only the user can add servers.", reads: true},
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

	add(s, tool{name: "get_server", title: "Server", about: "One server with what Jentera found installed there, and its AI accounts with their login status.", reads: true},
		func(ctx context.Context, c *call, in serverIn) (any, error) {
			v, err := s.server(ctx, c, in.ServerID)
			if err != nil {
				return nil, err
			}
			return struct {
				serverView
				Readiness any `json:"readiness"`
			}{s.viewServer(ctx, c, v, true), v.Readiness}, nil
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
