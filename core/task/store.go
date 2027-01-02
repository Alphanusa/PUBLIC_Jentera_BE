// Package task runs the work that an AI divided into tasks, each by a new Codex or Claude
// Code. The AI decides everything: the tasks, their order, account, and model. Jentera
// starts a task when those before it have passed, also when the AI is no longer there.
package task

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
)

// What a list can be.
const (
	Active    = "active"
	Paused    = "paused"
	Done      = "done"      // also of a task
	Cancelled = "cancelled" // also of a task
)

// What else a task can be.
const (
	Queued       = "queued"
	Running      = "running"
	WaitingInput = "waiting_input"
	WaitingLogin = "waiting_login"
	Checking     = "checking"
	Review       = "review" // the agent is ready, and somebody has to look
	Failed       = "failed"
)

// Why a task is queued.
const (
	ForTasks    = "tasks"
	ForAccount  = "account"
	ForParallel = "parallel"
	ForServer   = "server"
	ForResume   = "paused"
	ForAI       = "stopped"
	ForAccess   = "access"
	ForApproval = "approval" // of a person, for an account that has to be asked for
	ForHeavy    = "heavy"    // while Checking: other heavy commands run on the server
)

// ListRecord is a list of tasks.
type ListRecord struct {
	ID             uuid.UUID
	ConnectionID   uuid.UUID
	ChatID         uuid.UUID
	ActivityID     *uuid.UUID // of the chat, for which the tasks are (package audit)
	IdempotencyKey *string
	Title          string
	Status         string
	Held           bool // paused by somebody else than the AI
	MaxParallel    int
	Revision       int64
	CreatedAt      time.Time
	EndedAt        *time.Time

	ConnectionLabel string     `gorm:"->"`
	ChatLabel       string     `gorm:"->"`
	ProjectID       *uuid.UUID `gorm:"->"`
	ProjectName     *string    `gorm:"->"`
}

// Check is the result of the command that checks a task.
type Check struct {
	ExitCode *int      `json:"exit_code"` // nil when it is not certain
	Output   string    `json:"output"`    // the last part
	At       time.Time `json:"at"`
}

// Record is a task.
type Record struct {
	ID                uuid.UUID
	ListID            uuid.UUID
	Position          int
	Title             string
	Instructions      string
	InstructionsFile  *string
	Criteria          string
	CheckCommand      *string
	ServerID          uuid.UUID
	ServerName        string
	WorkingDirectory  string
	Branch            *string
	Provider          string
	AccountID         uuid.UUID
	AccountName       string
	AccountReason     string
	BackupAccountID   *uuid.UUID
	BackupAccountName *string
	Model             string
	ModelReason       string
	Effort            *string
	MCPs              []core.Ref  `gorm:"column:mcps;serializer:json"` // of the hub, that its agent may use
	Skills            []string    `gorm:"serializer:json"`             // names, that its agent gets
	MaxMinutes        int         // that an agent may work without a pause
	DependsOn         []uuid.UUID `gorm:"serializer:json"`
	Status            string
	WaitingFor        *string
	ApprovalID        *uuid.UUID // the question whether it may use an account
	ApprovedAccountID *uuid.UUID // that a person allowed it to use
	Attempt           int
	AIRetries         int    `gorm:"column:ai_retries"`
	Conversation      string // that the next attempt goes on with
	Note              string // what the next attempt is told
	Summary           string
	Links             []string `gorm:"serializer:json"`
	Error             *string
	Checked           *Check     `gorm:"serializer:json"`
	TriedAt           *time.Time // when the last attempt began
	StartedAt         *time.Time
	EndedAt           *time.Time
	CreatedAt         time.Time
}

// Over reports whether nothing more happens to the task by itself.
func (t *Record) Over() bool { return t.Status == Done || t.Status == Cancelled || t.Status == Failed }

// Moves reports whether the task goes on without the AI that made it: it runs, or waits for
// something else than an earlier task.
func (t *Record) Moves() bool {
	switch t.Status {
	case Running, WaitingInput, WaitingLogin, Checking:
		return true
	case Queued:
		return t.WaitingFor == nil || *t.WaitingFor != ForTasks
	}
	return false
}

// Needs reports whether somebody has to do something before the task can go on.
func (t *Record) Needs() bool {
	return t.Status == WaitingInput || t.Status == WaitingLogin || t.Status == Failed || t.Status == Review
}

// Filter narrows a list of lists; a zero field matches every list.
type Filter struct {
	ConnectionID uuid.UUID
	IDs          []uuid.UUID // with ConnectionID: or one of these
	ChatID       uuid.UUID
	ProjectID    uuid.UUID
	Active       *bool     // not done or cancelled
	OpenSince    time.Time // not ended before then
}

// Repository keeps the lists and tasks.
type Repository interface {
	// Create returns core.ErrDuplicate when the connection used the key before.
	Create(ctx context.Context, l *ListRecord, tasks []Record) error
	ByKey(ctx context.Context, connectionID uuid.UUID, key string) (*ListRecord, error)
	List(ctx context.Context, id uuid.UUID) (*ListRecord, error)
	// Lists returns the newest first.
	Lists(ctx context.Context, filter Filter, limit int) ([]ListRecord, error)
	// Open returns the lists with a task that still happens by itself, the oldest first.
	Open(ctx context.Context) ([]ListRecord, error)
	SaveList(ctx context.Context, l *ListRecord) error
	// Hand gives a list to another chat of its connection, and to what that chat does now.
	Hand(ctx context.Context, id, chatID uuid.UUID, activityID *uuid.UUID) error

	Task(ctx context.Context, id uuid.UUID) (*Record, error)
	// Tasks returns the tasks of lists by position.
	Tasks(ctx context.Context, listIDs []uuid.UUID) ([]Record, error)
	SaveTask(ctx context.Context, t *Record) error
	// Queued counts the queued tasks of every account.
	Queued(ctx context.Context) (map[uuid.UUID]int, error)
}
