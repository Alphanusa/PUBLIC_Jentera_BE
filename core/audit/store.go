package audit

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
)

// Log is one entry of the audit log. Details is a JSON object and never holds a
// password, token, link, key, or terminal output. Entries are never changed, only
// deleted after the retention period.
type Log struct {
	ID          uuid.UUID
	CreatedAt   time.Time
	Action      string
	Outcome     string
	ActorID     *uuid.UUID
	ActorName   *string
	ServerID    *uuid.UUID
	ServerName  *string
	SessionID   *uuid.UUID
	SessionName *string
	IP          string
	UserAgent   string
	RequestID   string
	Details     json.RawMessage
	// ActivityID and StepID are what an AI did it for.
	ActivityID *uuid.UUID
	StepID     *uuid.UUID
	// Notable is what a person should see by itself: it failed, deleted something, or
	// needed a permission.
	Notable bool
}

// MarshalJSON shows the entry as the API's AuditEvent.
func (l Log) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ID        uuid.UUID       `json:"id"`
		CreatedAt time.Time       `json:"created_at"`
		Action    string          `json:"action"`
		Outcome   string          `json:"outcome"`
		Actor     *core.Ref       `json:"actor"`
		Server    *core.Ref       `json:"server"`
		Session   *core.Ref       `json:"session"`
		Details   json.RawMessage `json:"details"`
		IP        string          `json:"ip"`
		RequestID string          `json:"request_id"`
		Activity  *uuid.UUID      `json:"activity_id"`
		Step      *uuid.UUID      `json:"step_id"`
		Notable   bool            `json:"notable"`
	}{l.ID, l.CreatedAt, l.Action, l.Outcome, core.RefOf(l.ActorID, l.ActorName), core.RefOf(l.ServerID, l.ServerName),
		core.RefOf(l.SessionID, l.SessionName), l.Details, l.IP, l.RequestID, l.ActivityID, l.StepID, l.Notable})
}

// Filter narrows the list of entries; a zero field matches every entry.
type Filter struct {
	ActorID, ServerID, SessionID, ActivityID, StepID, MCPID uuid.UUID
	Action, Outcome                                         string
	Notable                                                 bool // only those
	NoStep                                                  bool // only those outside the steps of an activity
}
