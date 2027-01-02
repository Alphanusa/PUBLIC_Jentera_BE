// Package ai runs the official Codex and Claude Code programs in terminals on servers.
// It keeps the list of accounts, never their credentials: the programs keep those on the
// servers, in a folder per account.
package ai

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
)

// Providers.
const (
	Codex  = "codex"
	Claude = "claude"
)

// Kinds of accounts.
const (
	KindSubscription = "subscription"
	KindTeam         = "team"
	KindAPIKey       = "api_key" // of the company, for everybody
	KindBuiltin      = "builtin" // the login that a person already had on a server
)

// MaxNote is how long the note of an account may be, in characters.
const MaxNote = 500

// Model is a model that an account may use. Without efforts it may use all of them.
type Model struct {
	ID      string   `json:"id"`
	Efforts []string `json:"efforts"`
}

// Limit is how much of a window of the provider's limit is used.
type Limit struct {
	UsedPercent float64    `json:"used_percent"`
	ResetsAt    *time.Time `json:"resets_at"`
}

// Limits is what the program last said about the limits of an account.
type Limits struct {
	FiveHour   *Limit        `json:"five_hour"`
	SevenDay   *Limit        `json:"seven_day"`
	Models     []ModelLimits `json:"models,omitempty"`
	MeasuredAt time.Time     `json:"measured_at"`
}

// ModelLimits are limits that the provider counts for one model, next to those for all.
type ModelLimits struct {
	Name     string `json:"name"`
	FiveHour *Limit `json:"five_hour"`
	SevenDay *Limit `json:"seven_day"`
}

// AccountRecord is one account.
type AccountRecord struct {
	ID           uuid.UUID
	Provider     string
	Label        string
	Email        string
	Kind         string
	Note         string     // of its owner, about when to use it
	AskFirst     bool       // an AI asks a person before every use
	MachineID    *uuid.UUID // the only server of one that belongs to a machine
	ProfileID    *uuid.UUID // of one that its machine manages; names its folder there
	OwnerID      *uuid.UUID // nil for one that everybody shares
	OwnerName    *string
	Plan         *string
	MaxSessions  int
	Models       []Model `gorm:"serializer:json"` // empty: every model
	DefaultModel *string
	Limits       *Limits `gorm:"serializer:json"`
	CreatedAt    time.Time
}

// What an account can be on a server.
const (
	LoggedIn     = "logged_in"
	OtherAccount = "other_account" // logged in with another email
	LoggedOut    = "logged_out"
	Expired      = "expired" // was logged in before
	CLIMissing   = "cli_missing"
	Disconnected = "disconnected"
	Unknown      = "unknown"
)

// How an account is logged in on a server.
const (
	MethodBrowser = "browser"
	MethodToken   = "token" // of a Claude subscription, put there by its owner
	MethodAPIKey  = "api_key"
)

// InstallRecord is an account on a server.
type InstallRecord struct {
	AccountID       uuid.UUID
	ServerID        uuid.UUID
	Enabled         bool
	Position        int
	Status          string // as last seen, so never Disconnected
	Email           *string
	Method          *string
	ExpiresAt       *time.Time
	KeyLast4        *string `gorm:"column:key_last4"`
	InstalledByID   *uuid.UUID
	InstalledByName *string
	InstalledAt     *time.Time
	CheckedAt       *time.Time

	ServerName     string `gorm:"->"`
	ServerPlatform string `gorm:"->"`
	ServerUsername string `gorm:"->"`
}

// CLIModel is a model that a program offers.
type CLIModel struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Efforts     []string `json:"efforts"`
}

// ProgramRecord is what is known about Codex or Claude Code on a server.
type ProgramRecord struct {
	ServerID  uuid.UUID
	Provider  string
	Path      string // "" when it is not there
	Version   string
	Home      string     // the home folder of the server's user
	Models    []CLIModel `gorm:"serializer:json"`
	ModelsAt  *time.Time
	CheckedAt time.Time
}

// States of a run.
const (
	Starting     = "starting"
	Working      = "working"
	WaitingInput = "waiting_input"
	Idle         = "idle"
	Limited      = "limited"
	Finished     = "finished"
	Failed       = "failed"
	// LoggedOut and Unknown are states too.
)

// RunRecord is one Codex or Claude Code in a terminal session.
type RunRecord struct {
	ID            uuid.UUID
	SessionID     *uuid.UUID // nil until its terminal is open
	SessionName   string
	ServerID      uuid.UUID
	ServerName    string
	Provider      string
	AccountID     uuid.UUID
	AccountLabel  string
	Model         string // "" for the program's own choice
	ModelUsed     *string
	Effort        *string
	State         string
	StateAt       time.Time
	ConnectionID  *uuid.UUID
	ChatID        *uuid.UUID
	ChatName      *string
	TaskID        *uuid.UUID
	TaskTitle     *string
	StartedByID   uuid.UUID
	StartedByName string
	ActivityID    *uuid.UUID // that it works for (package audit)
	MCPs          []core.Ref `gorm:"column:mcps;serializer:json"` // of the hub, that it may use
	MCPTokenHash  []byte     `gorm:"column:mcp_token_hash"`       // of the token that opens them while it runs
	Conversation  string     // the program's own id of the conversation
	Folder        string
	Message       string   // the last thing the agent said
	Results       []Result `gorm:"serializer:json"` // that it listed, the last time it did
	Problem       *string
	Turns         int // that ended
	InputTokens   *int64
	OutputTokens  *int64
	CachedTokens  *int64
	CostUSD       *float64 `gorm:"column:cost_usd"`
	MeasuredAt    *time.Time
	ReadBytes     int64 // of the events file
	ExitCode      *int
	StartedAt     time.Time
	EndedAt       *time.Time

	SessionStatus string `gorm:"->"`
	// The chat that leads the agent now: after a handover of its session it is not ChatID.
	LeaderID           *uuid.UUID `gorm:"->"`
	LeaderConnectionID *uuid.UUID `gorm:"->"`
}

// RunFilter narrows a list of runs; a zero field matches every run.
type RunFilter struct {
	AccountID  uuid.UUID
	ServerID   uuid.UUID
	Active     *bool
	SessionIDs []uuid.UUID
	TaskIDs    []uuid.UUID
	LeaderID   uuid.UUID
	StateSince time.Time // it has its state since then, or for a shorter time
	MCPToken   []byte    // its hash
}

// Repository keeps the accounts, programs, and runs.
type Repository interface {
	Accounts(ctx context.Context) ([]AccountRecord, error)
	Account(ctx context.Context, id uuid.UUID) (*AccountRecord, error)
	CreateAccount(ctx context.Context, a *AccountRecord) error
	UpdateAccount(ctx context.Context, a *AccountRecord, columns ...string) error
	// DeleteAccount returns ErrInUse while a run of the account has not ended.
	DeleteAccount(ctx context.Context, id uuid.UUID) error

	// Installs lists by server name, then priority. Zero ids match everything.
	Installs(ctx context.Context, accountID, serverID uuid.UUID) ([]InstallRecord, error)
	Install(ctx context.Context, accountID, serverID uuid.UUID) (*InstallRecord, error)
	// SaveInstall stores the columns, or all of a new one.
	SaveInstall(ctx context.Context, i *InstallRecord, columns ...string) error
	// SetServers enables an account on exactly these servers.
	SetServers(ctx context.Context, accountID uuid.UUID, serverIDs []uuid.UUID) error
	// SetAccounts enables exactly these accounts on a server, in this order.
	SetAccounts(ctx context.Context, serverID uuid.UUID, accountIDs []uuid.UUID) error

	Programs(ctx context.Context, serverID uuid.UUID) ([]ProgramRecord, error)
	SaveProgram(ctx context.Context, p *ProgramRecord) error

	// StartRun stores a run, or returns ErrFull when the account has its number already.
	StartRun(ctx context.Context, r *RunRecord) error
	UpdateRun(ctx context.Context, r *RunRecord, columns ...string) error
	DeleteRun(ctx context.Context, id uuid.UUID) error
	Run(ctx context.Context, id uuid.UUID) (*RunRecord, error)
	// Runs lists the newest first.
	Runs(ctx context.Context, filter RunFilter, limit int) ([]RunRecord, error)
	// Usage returns the account and numbers of the runs that used something since then.
	Usage(ctx context.Context, since time.Time) ([]RunRecord, error)
}
