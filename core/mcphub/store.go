// Package mcphub lets the AI apps and agents of a person use MCP servers, such as that of
// Penpot, that the person added once. Every call goes through Jentera, which adds the key,
// checks what the person allows, and keeps a log. An app calls through the tools of
// package mcp, and an agent on a server through an address of its own (agent.go). Neither
// ever gets a key.
package mcphub

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/alphanusa/public_jentera_be/core"
)

// What a tool may be used for.
const (
	Allow = "allow"
	Ask   = "ask" // a person agrees to every call
	Off   = "off"
)

// How a server knows who is there.
const (
	AuthNone   = "none" // or by a key in the address
	AuthHeader = "header"
	AuthLogin  = "oauth"
)

const (
	StatusReady       = "ready"
	StatusLoginNeeded = "login_needed"
	StatusFailed      = "failed"
)

// Record is an MCP server that a person added. The gorm tags are only for storage that
// uses GORM.
type Record struct {
	ID            uuid.UUID
	OwnerID       uuid.UUID
	OwnerName     string
	Name          string
	Slug          string // the name for programs
	URL           string // without its query, which may be a key
	Note          string // for the AI
	Auth          string
	Secret        []byte
	Status        string
	Problem       *string
	CheckedAt     *time.Time
	Instructions  string            // of the server, for the AI
	Tools         []*sdk.Tool       `gorm:"serializer:json"`
	Changing      string            // the rule for a tool that does not say that it only reads
	Rules         map[string]string `gorm:"serializer:json"` // that a person chose, by tool
	CallLimit     *int              // calls of one agent before it is paused
	RestorePoints bool
	CreatedAt     time.Time
}

// Repository is the storage this package needs. What is not there is core.ErrNotFound,
// and a second one with the slug of another of the same owner core.ErrDuplicate.
type Repository interface {
	Create(ctx context.Context, m *Record) error
	Find(ctx context.Context, id uuid.UUID) (*Record, error)
	// List returns those of owner, or of everyone when it is nil, by name.
	List(ctx context.Context, owner *uuid.UUID) ([]Record, error)
	Update(ctx context.Context, m *Record, columns ...string) error
	Delete(ctx context.Context, id uuid.UUID) error
}

func (m *Record) ref() core.Ref { return core.Ref{ID: m.ID, Name: m.Name} }

// Command is the name of the server in Codex and Claude Code. The prefix keeps it apart
// from one that the person has there.
func (m *Record) command() string { return "jentera_" + m.Slug }

func (m *Record) tool(name string) *sdk.Tool {
	if i := slices.IndexFunc(m.Tools, func(t *sdk.Tool) bool { return t.Name == name }); i >= 0 {
		return m.Tools[i]
	}
	return nil
}

func (m *Record) rule(t *sdk.Tool) string {
	if rule := m.Rules[t.Name]; rule != "" {
		return rule
	}
	if reads(t) {
		return Allow
	}
	return m.Changing
}

// reads and destroys tell what the server says of a tool, which proves nothing.
func reads(t *sdk.Tool) bool { return t.Annotations != nil && t.Annotations.ReadOnlyHint }

func destroys(t *sdk.Tool) bool {
	return !reads(t) && t.Annotations != nil && t.Annotations.DestructiveHint != nil && *t.Annotations.DestructiveHint
}

// Tool is a tool as the API shows it.
type Tool struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	ReadOnly    bool   `json:"read_only"`   // as the server says
	Destructive bool   `json:"destructive"` // as the server says
	Rule        string `json:"rule"`
	Chosen      bool   `json:"chosen"` // by a person, for this tool
}

// Server is an MCP server as the API shows it. It says that there is a key, never which.
type Server struct {
	ID            uuid.UUID  `json:"id"`
	Name          string     `json:"name"`
	URL           string     `json:"url"`
	Note          string     `json:"note"`
	Owner         core.Ref   `json:"owner"`
	Auth          string     `json:"auth"`
	KeyInURL      bool       `json:"key_in_url"`
	Header        *string    `json:"header"` // that carries the key
	Status        string     `json:"status"`
	Problem       *string    `json:"problem"`
	CheckedAt     *time.Time `json:"checked_at"`
	Changing      string     `json:"changing"`
	CallLimit     *int       `json:"call_limit"`
	RestorePoints *bool      `json:"restore_points"` // nil when the server cannot make them
	Tools         []Tool     `json:"tools"`
	CreatedAt     time.Time  `json:"created_at"`
}

func (s *Service) view(m *Record) *Server {
	v := &Server{ID: m.ID, Name: m.Name, URL: m.URL, Note: m.Note, Owner: core.Ref{ID: m.OwnerID, Name: m.OwnerName}, Auth: m.Auth, Status: m.Status, Problem: m.Problem,
		CheckedAt: m.CheckedAt, Changing: m.Changing, CallLimit: m.CallLimit, Tools: []Tool{}, CreatedAt: m.CreatedAt}
	if keys, err := s.open(m); err == nil {
		v.KeyInURL = keys.Query != ""
		if keys.Header != "" {
			v.Header = &keys.Header
		}
	}
	if m.restores() != "" {
		v.RestorePoints = &m.RestorePoints
	}
	for _, t := range m.Tools {
		title := t.Title
		if title == "" && t.Annotations != nil {
			title = t.Annotations.Title
		}
		v.Tools = append(v.Tools, Tool{Name: t.Name, Title: title, Description: t.Description, ReadOnly: reads(t), Destructive: destroys(t), Rule: m.rule(t), Chosen: m.Rules[t.Name] != ""})
	}
	return v
}

// secret is what opens a server. It is kept encrypted.
type secret struct {
	Query  string `json:"query,omitempty"` // of the address
	Header string `json:"header,omitempty"`
	Key    string `json:"key,omitempty"`
	Login  *login `json:"login,omitempty"`
}

func (m *Record) label() string { return "mcp " + m.ID.String() }

func (s *Service) open(m *Record) (*secret, error) {
	keys := &secret{}
	if m.Secret == nil {
		return keys, nil
	}
	raw, err := s.Vault.Open(m.label(), m.Secret)
	if err != nil {
		return nil, err
	}
	return keys, json.Unmarshal(raw, keys)
}

func (s *Service) seal(m *Record, keys *secret) error {
	raw, err := json.Marshal(keys)
	if err == nil {
		m.Secret = s.Vault.Seal(m.label(), raw)
	}
	return err
}

// slug makes a name that every program takes.
func slug(name string) string {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
	s := strings.Join(words, "_")
	if s == "" {
		s = "mcp"
	}
	return strings.Trim(s[:min(len(s), 24)], "_")
}
