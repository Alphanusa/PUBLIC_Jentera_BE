package terminal

import (
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
)

const (
	StatusRunning      = "running"
	StatusDisconnected = "disconnected"
	StatusEnded        = "ended"
)

// Record is one terminal on a server.
type Record struct {
	ID               uuid.UUID
	ServerID         uuid.UUID
	ServerName       string `gorm:"->"` // from server.servers
	ServerPlatform   string `gorm:"->"`
	Name             string
	Purpose          string
	WorkingDirectory string
	Persistent       bool
	Status           string
	EndedReason      *string
	Cols             int
	Rows             int
	LoginID          *string
	BootID           *string
	ControlID        *uuid.UUID // of a user or a chat
	ControlName      *string
	ControlKind      *string // ControlUser or ControlAI
	ControlSince     *time.Time
	ControlLocal     bool // a person at the PC holds control
	Recording        bool // some of its output was recorded
	CreatedByID      uuid.UUID
	CreatedByName    string
	CreatedAt        time.Time
	LastActivityAt   time.Time
	EndedAt          *time.Time
	ConnectionID     *uuid.UUID // of the AI that opened it
	ChatID           *uuid.UUID // that works in it now

	Names Names `gorm:"embedded"`

	// What runs instead of a shell. Only for start.
	Command []string          `gorm:"-"`
	Env     map[string]string `gorm:"-"`
}

// Names is what a session shows about its connection, chat, and project. They are of
// other modules and can change while it runs.
type Names struct {
	ConnectionLabel *string    `gorm:"->"`
	ChatLabel       *string    `gorm:"->"`
	ProjectID       *uuid.UUID `gorm:"->"`
	ProjectName     *string    `gorm:"->"`
	// ChatConnectionID is not ConnectionID after a handover to a chat of another one.
	ChatConnectionID    *uuid.UUID `gorm:"->"`
	ChatConnectionLabel *string    `gorm:"->"`
}

// Controller returns the AI connection that works in the session now, or nil.
func (row *Record) Controller() *core.Ref {
	if row.Names.ChatConnectionID != nil {
		return core.RefOf(row.Names.ChatConnectionID, row.Names.ChatConnectionLabel)
	}
	return core.RefOf(row.ConnectionID, row.Names.ConnectionLabel)
}

// Who holds control.
const (
	ControlUser = "user"
	ControlAI   = "ai" // a chat
)

const (
	OriginManual = "manual"
	OriginAI     = "ai"
)

// Filter narrows the list; a zero field matches every session.
type Filter struct {
	ServerID     uuid.UUID
	Active       *bool
	ProjectID    uuid.UUID
	ChatID       uuid.UUID
	ConnectionID uuid.UUID
	Origin       string
	// VisibleTo is an AI connection: only what it opened, works in, or was given with IDs.
	VisibleTo uuid.UUID
	IDs       []uuid.UUID
}
