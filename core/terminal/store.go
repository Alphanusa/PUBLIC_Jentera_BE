package terminal

import (
	"time"

	"github.com/google/uuid"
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
	ControlID        *uuid.UUID
	ControlName      *string
	ControlSince     *time.Time
	ControlLocal     bool // a person at the PC holds control
	Recording        bool // some of its output was recorded
	CreatedByID      uuid.UUID
	CreatedByName    string
	CreatedAt        time.Time
	LastActivityAt   time.Time
	EndedAt          *time.Time
}

// Filter narrows the list; a zero field matches every session.
type Filter struct {
	ServerID uuid.UUID
	Active   *bool
}
