package approval

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

const (
	StatusPending   = "pending"
	StatusApproved  = "approved"
	StatusDenied    = "denied"
	StatusExpired   = "expired"
	StatusCancelled = "cancelled"
)

// Record is one sudo request. The gorm tags are only for storage that uses GORM.
type Record struct {
	ID           uuid.UUID
	ServerID     uuid.UUID
	ServerName   string `gorm:"->"`
	Nonce        string
	Raw          []byte // exactly as received: the signature covers these bytes
	Username     string
	Exe          string
	Argv         []string `gorm:"serializer:json"`
	Reason       string
	WritableArgs []string `gorm:"serializer:json"`
	Terminal     bool     // the command gets the terminal: what is typed there goes to a root program
	SessionID    *uuid.UUID
	SessionName  *string
	SessionCheck string
	// The AI that asks, as far as is known.
	ConnectionID   *uuid.UUID
	ConnectionName *string
	ChatID         *uuid.UUID
	ChatName       *string
	ActivityID     *uuid.UUID // what it was doing (package audit)
	StepID         *uuid.UUID
	Status         string
	RuleID         *uuid.UUID
	DecidedByID    *uuid.UUID
	DecidedByName  *string
	DecidedAt      *time.Time
	Confirmation   json.RawMessage
	DeliveredAt    *time.Time
	CreatedAt      time.Time
	ExpiresAt      time.Time
}

// Rule allows exactly one command on one server from now on.
type Rule struct {
	ID            uuid.UUID
	ServerID      uuid.UUID
	ServerName    string `gorm:"->"`
	Exe           string
	Argv          []string `gorm:"serializer:json"`
	CreatedByID   uuid.UUID
	CreatedByName string
	CreatedAt     time.Time
	RevokedAt     *time.Time
}

// Repository is the storage this package needs. Find, FindNonce, FindRule, and
// RevokeRule return core.ErrNotFound for what is not there.
type Repository interface {
	Create(ctx context.Context, request *Record) error
	Find(ctx context.Context, id uuid.UUID) (*Record, error)
	FindNonce(ctx context.Context, serverID uuid.UUID, nonce string) (*Record, error)
	CountPending(ctx context.Context, serverID uuid.UUID) (int, error)
	// OfConnection returns the last requests of an AI connection, newest first.
	OfConnection(ctx context.Context, connectionID uuid.UUID, limit int) ([]Record, error)
	Pending(ctx context.Context) ([]uuid.UUID, error)
	// Decide stores the status and decision of request, with rule unless it is nil. It
	// reports false, and changes nothing, when the stored request is not pending or has
	// expired: of two answers at the same time, one wins.
	Decide(ctx context.Context, request *Record, rule *Rule) (bool, error)
	// Move changes the status if it is still from.
	Move(ctx context.Context, id uuid.UUID, from, to string) (bool, error)
	Delivered(ctx context.Context, id uuid.UUID, at time.Time) error
	// Expire marks the pending requests whose time is over and returns their ids.
	Expire(ctx context.Context, now time.Time) ([]uuid.UUID, error)

	Rules(ctx context.Context) ([]Rule, error)
	// FindRule returns a rule in force for exactly this command.
	FindRule(ctx context.Context, serverID uuid.UUID, exe string, argv []string) (*Rule, error)
	RevokeRule(ctx context.Context, id uuid.UUID, at time.Time) (*Rule, error)

	// SudoConfirmation is the shared setting; SetSudoConfirmation reports false when it
	// is no longer from.
	SudoConfirmation(ctx context.Context) (string, error)
	SetSudoConfirmation(ctx context.Context, from, to string) (bool, error)
}
