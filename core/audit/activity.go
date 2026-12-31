package audit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
)

const (
	// idle is how long a chat may do nothing before it has to say again what it does.
	idle = 4 * time.Hour

	// MaxPurpose and MaxStep are in characters.
	MaxPurpose = 300
	MaxStep    = 100
)

// ActivityRecord is what an AI does for one purpose: a chat, or an agent that the chat
// started. The gorm tags are only for storage that uses GORM.
type ActivityRecord struct {
	ID             uuid.UUID
	Purpose        string
	ActorID        uuid.UUID
	ActorName      string
	ConnectionID   uuid.UUID
	ConnectionName string
	ChatID         *uuid.UUID
	ChatName       *string
	Provider       *string    // of the agent; nil for the chat itself
	SessionID      *uuid.UUID // of the agent
	SessionName    *string
	TaskID         *uuid.UUID // of the agent
	TaskTitle      *string
	ParentID       *uuid.UUID
	StepID         *uuid.UUID // that goes on now
	StartedAt      time.Time
	LastAt         time.Time
	EndedAt        *time.Time

	ParentPurpose *string `gorm:"->"`
	StepName      *string `gorm:"->"`
}

// Open reports whether more can be done for the purpose. An agent has one for as long as
// it runs.
func (a *ActivityRecord) Open() bool {
	return a.EndedAt == nil && (a.Provider != nil || time.Since(a.LastAt) < idle)
}

// StepRecord is a part of an activity.
type StepRecord struct {
	ID         uuid.UUID
	ActivityID uuid.UUID
	Name       string
	StartedAt  time.Time
}

// Count is how often an activity did the same thing in one step.
type Count struct {
	ActivityID uuid.UUID
	Key        string
	StepID     *uuid.UUID
	Action     string
	ServerID   *uuid.UUID
	ServerName *string
	MCPID      *uuid.UUID `gorm:"column:mcp_id"`
	MCPName    *string    `gorm:"column:mcp_name"`
	Total      int
	Failed     int
	Notable    int
}

// countOf returns the entry as a count of one, or nil when it belongs to no activity.
func countOf(l *Log, mcp core.Ref) *Count {
	if l.ActivityID == nil {
		return nil
	}
	c := &Count{ActivityID: *l.ActivityID, StepID: l.StepID, Action: l.Action, ServerID: l.ServerID, ServerName: l.ServerName, Total: 1}
	c.MCPID, c.MCPName = columns(mcp)
	key := []string{l.Action}
	for _, id := range []*uuid.UUID{l.StepID, l.ServerID, c.MCPID} {
		if id == nil {
			key = append(key, "-")
		} else {
			key = append(key, id.String())
		}
	}
	c.Key = strings.Join(key, " ")
	if l.Outcome != Success {
		c.Failed = 1
	}
	if l.Notable {
		c.Notable = 1
	}
	return c
}

// ErrPurpose is for an AI that acts without having said what for.
var ErrPurpose = core.NewError(http.StatusConflict, "purpose_required", "First say what you are going to do: call set_purpose with one short sentence, then repeat this call. "+
	"If you have no tool set_purpose, ask the user to refresh the Jentera connection in this app")

func words(field, text string, max int) (string, error) {
	text = strings.Join(strings.Fields(strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), "")), " ")
	if text == "" || utf8.RuneCountInString(text) > max {
		return "", core.NewError(http.StatusBadRequest, "validation_error", fmt.Sprintf("%s is needed, with at most %d characters", field, max))
	}
	return text, nil
}

// Begin starts a new activity of the chat in ctx, and returns ctx for what is done in it.
// The one before is over, unless it is for the same.
func (s *Service) Begin(ctx context.Context, purpose string) (context.Context, error) {
	purpose, err := words("purpose", purpose, MaxPurpose)
	if err != nil {
		return ctx, err
	}
	via := core.ViaFrom(ctx)
	last, err := s.Latest(ctx, via.Chat.ID)
	if err != nil {
		return ctx, err
	}
	if last != nil && last.Open() && last.Purpose == purpose {
		via.Activity, via.Step = &last.ID, last.StepID
		return core.WithVia(ctx, via), nil
	}
	if last != nil {
		if err := s.End(ctx, last.ID); err != nil {
			return ctx, err
		}
	}
	return s.begin(ctx, &ActivityRecord{Purpose: purpose})
}

// BeginAgent starts the activity of an agent that the AI in ctx starts, as a part of what
// that AI does. The purpose may be long, and is cut then.
func (s *Service) BeginAgent(ctx context.Context, purpose, provider string, task *core.Ref) (context.Context, error) {
	line, _, _ := strings.Cut(strings.TrimSpace(purpose), "\n")
	if runes := []rune(line); len(runes) > MaxPurpose {
		line = string(runes[:MaxPurpose-1]) + "…"
	}
	purpose, err := words("purpose", line, MaxPurpose)
	if err != nil {
		return ctx, err
	}
	a := &ActivityRecord{Purpose: purpose, Provider: &provider, ParentID: core.ViaFrom(ctx).Activity}
	if task != nil {
		a.TaskID, a.TaskTitle = &task.ID, &task.Name
	}
	return s.begin(ctx, a)
}

func (s *Service) begin(ctx context.Context, a *ActivityRecord) (context.Context, error) {
	via, actor, now := core.ViaFrom(ctx), core.Actor(ctx), time.Now()
	a.ID, a.ActorID, a.ActorName, a.ConnectionID, a.ConnectionName, a.StartedAt, a.LastAt = core.NewID(), actor.ID, actor.Name, via.Connection.ID, via.Connection.Name, now, now
	if via.Chat != nil {
		a.ChatID, a.ChatName = &via.Chat.ID, &via.Chat.Name
	}
	if err := s.repo.CreateActivity(ctx, a); err != nil {
		return ctx, err
	}
	via.Activity, via.Step = &a.ID, nil
	return core.WithVia(ctx, via), nil
}

// InSession notes the terminal in which an agent works for an activity.
func (s *Service) InSession(ctx context.Context, id uuid.UUID, session core.Ref) error {
	return s.repo.SetSession(ctx, id, session)
}

// Latest returns the last activity of a chat itself, or nil.
func (s *Service) Latest(ctx context.Context, chatID uuid.UUID) (*ActivityRecord, error) {
	a, err := s.repo.LatestActivity(ctx, chatID)
	if errors.Is(err, core.ErrNotFound) {
		return nil, nil
	}
	return a, err
}

// Activity returns an activity by its id.
func (s *Service) Activity(ctx context.Context, id uuid.UUID) (*ActivityRecord, error) {
	return s.repo.Activity(ctx, id)
}

// End closes an activity. Closing it again changes nothing.
func (s *Service) End(ctx context.Context, id uuid.UUID) error {
	return s.repo.EndActivity(ctx, id, time.Now())
}

// Step returns the step of an activity with this name, and makes it when it is new. With
// now it is the one that goes on from here.
func (s *Service) Step(ctx context.Context, activityID uuid.UUID, name string, now bool) (*StepRecord, error) {
	name, err := words("the name of the step", name, MaxStep)
	if err != nil {
		return nil, err
	}
	step := &StepRecord{ID: core.NewID(), ActivityID: activityID, Name: name, StartedAt: time.Now()}
	if err := s.repo.SaveStep(ctx, step); err != nil {
		return nil, err
	}
	if now {
		return step, s.repo.SetStep(ctx, activityID, step.ID)
	}
	return step, nil
}

// StepOf returns a step by its id.
func (s *Service) StepOf(ctx context.Context, id uuid.UUID) (*StepRecord, error) {
	return s.repo.Step(ctx, id)
}

// At returns via as working on an activity, in the step that goes on there now.
func (s *Service) At(ctx context.Context, via core.Via, activityID *uuid.UUID) core.Via {
	if activityID == nil {
		return via
	}
	via.Activity, via.Step = activityID, nil
	if a, err := s.repo.Activity(ctx, *activityID); err == nil {
		via.Step = a.StepID
	}
	return via
}
