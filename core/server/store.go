package server

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Record is a server that Jentera signs in to. The keys are encrypted Ed25519 seeds.
type Record struct {
	ID       uuid.UUID
	Name     string
	Platform string
	Agent    bool // the agent there connects to Jentera, and not the other way round
	Host     string
	Port     int
	Username string // with Agent the account it runs in, only to be shown
	// shortcut: unused, but the Android app up to 0.1.3 rejects a server without it. Drop it with its column once nobody has that app.
	Environment     string
	Tags            []string `gorm:"serializer:json"`
	Description     string
	ProjectFolder   string // as chosen, "" for the default; with Agent as the computer says
	HeavyLimit      int    // how many heavy commands may run at once, 0 for any number
	Enabled         bool
	LoginKey        []byte
	PermitKey       []byte
	HostKey         *string // as in known_hosts, nil until a user confirmed it
	AgentVersion    *string
	Sudo            string
	SudoHeldReason  *string
	Readiness       json.RawMessage
	LastConnectedAt *time.Time
	CreatedByID     *uuid.UUID // who added it, nil for a server from before this was kept
	CreatedByName   *string
	CreatedAt       time.Time
	UpdatedAt       time.Time

	Enrollment     *Enrollment `gorm:"-"`
	ActiveSessions int         `gorm:"-"`
}

// Enrollment is one single-use install link.
type Enrollment struct {
	ID        uuid.UUID
	ServerID  uuid.UUID
	TokenHash []byte
	CreatedAt time.Time
	ExpiresAt time.Time
	UsedAt    *time.Time
}
