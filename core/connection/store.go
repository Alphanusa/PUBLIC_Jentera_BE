package connection

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// App is an AI app as it names itself. Host is where its own description comes from,
// or empty when it only registered itself.
type App struct {
	Name string `json:"name"`
	Host string `json:"host"`
}

// Record is a connection. The gorm tags are only for storage that uses GORM.
type Record struct {
	ID             uuid.UUID
	ClientID       string
	App            App `gorm:"embedded;embeddedPrefix:app_"`
	OwnerID        uuid.UUID
	OwnerName      string
	Label          string
	Access         Access `gorm:"serializer:json"`
	ChatAccountID  *uuid.UUID
	LastUsedAt     *time.Time
	CreatedAt      time.Time
	RevokedAt      *time.Time
	Chats          int `gorm:"->"`
	ActiveSessions int `gorm:"->"`
}

// ChatRecord is a chat with the names of what it belongs to.
type ChatRecord struct {
	ID              uuid.UUID
	ConnectionID    uuid.UUID
	ProjectID       *uuid.UUID
	OriginalLabel   string
	OriginalProject string
	Label           string
	Summary         string
	RoleVersion     string // of the guide of its role that it got, or ""
	CreatedAt       time.Time
	LastActiveAt    time.Time

	ConnectionLabel string  `gorm:"->"`
	App             App     `gorm:"embedded;embeddedPrefix:app_;->"`
	ProjectName     *string `gorm:"->"`
	ProjectOriginal *string `gorm:"->"` // its name before a user corrected it
	ActiveSessions  int     `gorm:"->"`
	// References are those of the project.
	References []Reference `gorm:"column:project_refs;->;serializer:json"`
}

// ProjectRecord is a group of chats.
type ProjectRecord struct {
	ID           uuid.UUID
	App          App `gorm:"embedded;embeddedPrefix:app_"`
	OriginalName string
	Name         string
	References   []Reference `gorm:"column:refs;serializer:json"`
	CreatedAt    time.Time
}

// FolderRecord is a folder that a chat worked in.
type FolderRecord struct {
	ProjectID  *uuid.UUID
	ServerID   uuid.UUID
	ServerName string
	Path       string
	ChatID     uuid.UUID
	ChatLabel  string
	LastUsedAt time.Time
}

// AccessRecord is what an AI asked a person for.
type AccessRecord struct {
	ID            uuid.UUID
	ConnectionID  uuid.UUID
	ChatID        *uuid.UUID
	Kind          string
	ObjectID      *uuid.UUID
	ObjectName    *string
	Folder        *string
	Repo          *string    // OWNER/NAME
	ServerID      *uuid.UUID // of an account
	ServerName    *string
	TaskID        *uuid.UUID // that wants to use the account
	TaskTitle     *string
	ActivityID    *uuid.UUID // what the AI was doing (package audit)
	StepID        *uuid.UUID
	Tool          *string    // of an MCP server
	Arguments     *string    // of the tool, exactly as they go there
	SessionID     *uuid.UUID // of the agent that asks
	SessionName   *string
	Reason        string
	Status        string
	ForChat       bool // the answer is for every use of the tool in the chat
	DecidedByID   *uuid.UUID
	DecidedByName *string
	DecidedAt     *time.Time
	CreatedAt     time.Time

	OwnerID         uuid.UUID `gorm:"->"`
	ConnectionLabel string    `gorm:"->"`
	ChatLabel       *string   `gorm:"->"`
	Purpose         *string   `gorm:"->"`
	StepName        *string   `gorm:"->"`
}

// ChatFilter narrows a list of chats; a zero field matches every chat.
type ChatFilter struct {
	ConnectionID uuid.UUID
}

// Repository is the storage this package needs. Everything that is not there is
// core.ErrNotFound, and a revoked connection is not there.
type Repository interface {
	Create(ctx context.Context, c *Record) error
	Find(ctx context.Context, id uuid.UUID) (*Record, error)
	// List returns the connections of owner, or of everyone when it is nil, the last
	// used first.
	List(ctx context.Context, owner *uuid.UUID) ([]Record, error)
	Update(ctx context.Context, c *Record, columns ...string) error
	// Extend adds a server or a folder to the access in one step, so that two answers at
	// the same time both count.
	Extend(ctx context.Context, id uuid.UUID, change func(*Access)) error
	Revoke(ctx context.Context, id uuid.UUID, at time.Time) (bool, error)
	Used(ctx context.Context, id uuid.UUID, at time.Time) error

	// SaveChat creates the chat, or finds the one with the same connection and original
	// names and marks it active. It sets the chat to the stored one.
	SaveChat(ctx context.Context, chat *ChatRecord) error
	FindChat(ctx context.Context, id uuid.UUID) (*ChatRecord, error)
	Chats(ctx context.Context, filter ChatFilter) ([]ChatRecord, error)
	// UpdateChat fails with core.ErrDuplicate when the connection has a chat with the same
	// original names.
	UpdateChat(ctx context.Context, chat *ChatRecord, columns ...string) error

	// SaveProject creates the project, or sets it to the stored one of the same app and
	// original name.
	SaveProject(ctx context.Context, project *ProjectRecord) error
	FindProject(ctx context.Context, id uuid.UUID) (*ProjectRecord, error)
	Projects(ctx context.Context) ([]ProjectRecord, error)
	UpdateProject(ctx context.Context, project *ProjectRecord, columns ...string) error
	// Folders returns the folders of the AI's sessions, the last used first.
	Folders(ctx context.Context) ([]FolderRecord, error)

	CreateAccess(ctx context.Context, r *AccessRecord) error
	FindAccess(ctx context.Context, id uuid.UUID) (*AccessRecord, error)
	// PendingAccess returns the open requests to owner, or to everyone when it is nil,
	// newest first.
	PendingAccess(ctx context.Context, owner *uuid.UUID) ([]AccessRecord, error)
	// DecideAccess stores the answer unless there is one already.
	DecideAccess(ctx context.Context, r *AccessRecord) (bool, error)
	// MoveAccess changes the status of a request that still has the status from.
	MoveAccess(ctx context.Context, id uuid.UUID, from, to string) (bool, error)
	// AllowedInChat reports whether an answer about a tool of an MCP server was for the
	// whole chat. AskAgain ends that for every chat.
	AllowedInChat(ctx context.Context, chatID, mcpID uuid.UUID, tool string) (bool, error)
	AskAgain(ctx context.Context, mcpID uuid.UUID) error
	// ApprovedAccess returns the oldest request that asks for the same as like, for no
	// task, and that a person approved since then.
	ApprovedAccess(ctx context.Context, like *AccessRecord, since time.Time) (*AccessRecord, error)
	// Granted returns the sessions and task lists that a person opened to a connection.
	Granted(ctx context.Context, connectionID uuid.UUID, kind string) ([]uuid.UUID, error)
}
