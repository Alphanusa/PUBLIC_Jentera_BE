package action

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// What an AI did.
const (
	KindOpenSession = "open_session"
	KindCommand     = "command"
	KindInput       = "input"
	KindPrompt      = "prompt"
	KindFileRead    = "file_read"
	KindFileWrite   = "file_write"
	KindFileMkdir   = "file_mkdir"
	KindFileMove    = "file_move"
	KindFileDelete  = "file_delete"
	KindCheck       = "check" // the command that checks a task
)

const (
	StatusRunning     = "running"
	StatusSuccess     = "success"
	StatusFailed      = "failed"
	StatusTimedOut    = "timed_out"
	StatusInterrupted = "interrupted"
	StatusUnknown     = "unknown" // the connection broke, so nobody knows
)

// Record is one step of an AI. The gorm tags are only for storage that uses GORM.
type Record struct {
	ID           uuid.UUID
	ConnectionID uuid.UUID
	ChatID       *uuid.UUID
	ServerID     *uuid.UUID
	ServerName   *string
	SessionID    *uuid.UUID
	SessionName  *string
	Kind         string
	Content      string
	Purpose      string
	Status       string
	ExitCode     *int
	CreatedAt    time.Time
	FinishedAt   *time.Time

	ConnectionLabel string  `gorm:"->"`
	ChatLabel       *string `gorm:"->"`
}

// Filter narrows the list; a zero field matches every step.
type Filter struct {
	SessionID, ChatID, ServerID uuid.UUID
}

// Repository is the storage this package needs.
type Repository interface {
	Create(ctx context.Context, r *Record) error
	// Finish stores the status, exit code, and end of r.
	Finish(ctx context.Context, r *Record) error
	// Abandon marks every running step as unknown: the process that ran them is gone.
	Abandon(ctx context.Context, at time.Time) error
}
