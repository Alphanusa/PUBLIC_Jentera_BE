package audit

import (
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
)

// ActivityFilter narrows a list of activities; a zero field matches every one.
type ActivityFilter struct {
	ConnectionID, ChatID, ParentID, SessionID, TaskID uuid.UUID
	TopLevel                                          bool // without those of agents that another activity started
}

// Activity is an activity as the API shows it. The purpose and the names of the steps are
// what the AI says; the numbers are what Jentera saw.
type Activity struct {
	ID         uuid.UUID  `json:"id"`
	Purpose    string     `json:"purpose"`
	Actor      core.Ref   `json:"actor"`
	Connection core.Ref   `json:"connection"`
	Chat       *core.Ref  `json:"chat"`
	Parent     *core.Ref  `json:"parent"` // with its purpose as the name
	Agent      *Agent     `json:"agent"`  // nil when the chat itself does it
	Step       *core.Ref  `json:"step"`   // the last one
	StartedAt  time.Time  `json:"started_at"`
	LastAt     time.Time  `json:"last_at"`
	Open       bool       `json:"open"`
	EndedAt    *time.Time `json:"ended_at"`
	Tally
	Steps []*Step `json:"steps,omitempty"` // only for one activity
}

// Agent is who works on an activity that the chat gave away.
type Agent struct {
	Provider string    `json:"provider"`
	Session  *core.Ref `json:"session"`
	Task     *core.Ref `json:"task"`
}

// Step is a part of an activity. The one without an id holds what belongs to no step.
type Step struct {
	ID        *uuid.UUID `json:"id"`
	Name      string     `json:"name"`
	StartedAt *time.Time `json:"started_at"`
	Tally
}

// Tally is what was done, by kind.
type Tally struct {
	Total   int     `json:"total"`
	Failed  int     `json:"failed"`
	Notable int     `json:"notable"`
	Summary []*Kind `json:"summary"`
}

// Kind is how often the same was done: the most frequent first.
type Kind struct {
	Action string    `json:"action"`
	Server *core.Ref `json:"server"`
	MCP    *core.Ref `json:"mcp"`
	Total  int       `json:"total"`
	Failed int       `json:"failed"`
}

func same(a, b *core.Ref) bool { return a == b || a != nil && b != nil && a.ID == b.ID }

func (t *Tally) add(c *Count) {
	t.Total, t.Failed, t.Notable = t.Total+c.Total, t.Failed+c.Failed, t.Notable+c.Notable
	server, mcp := core.RefOf(c.ServerID, c.ServerName), core.RefOf(c.MCPID, c.MCPName)
	for _, k := range t.Summary {
		if k.Action == c.Action && same(k.Server, server) && same(k.MCP, mcp) {
			k.Total, k.Failed = k.Total+c.Total, k.Failed+c.Failed
			return
		}
	}
	t.Summary = append(t.Summary, &Kind{Action: c.Action, Server: server, MCP: mcp, Total: c.Total, Failed: c.Failed})
}

// ViewActivity returns a stored activity as the API shows it. counts may hold those of
// others too.
func ViewActivity(a *ActivityRecord, counts []Count) *Activity {
	v := &Activity{ID: a.ID, Purpose: a.Purpose, Actor: core.Ref{ID: a.ActorID, Name: a.ActorName}, Connection: core.Ref{ID: a.ConnectionID, Name: a.ConnectionName},
		Chat: core.RefOf(a.ChatID, a.ChatName), Parent: core.RefOf(a.ParentID, a.ParentPurpose), Step: core.RefOf(a.StepID, a.StepName),
		StartedAt: a.StartedAt, LastAt: a.LastAt, Open: a.Open(), EndedAt: a.EndedAt, Tally: Tally{Summary: []*Kind{}}}
	if a.Provider != nil {
		v.Agent = &Agent{Provider: *a.Provider, Session: core.RefOf(a.SessionID, a.SessionName), Task: core.RefOf(a.TaskID, a.TaskTitle)}
	}
	for i := range counts {
		if counts[i].ActivityID == a.ID {
			v.add(&counts[i])
		}
	}
	return v
}

// ViewSteps returns the steps of an activity with what was done in each. What was done
// before the first one comes first, without an id.
func ViewSteps(steps []StepRecord, counts []Count) []*Step {
	views := []*Step{{Tally: Tally{Summary: []*Kind{}}}}
	for i := range steps {
		views = append(views, &Step{ID: &steps[i].ID, Name: steps[i].Name, StartedAt: &steps[i].StartedAt, Tally: Tally{Summary: []*Kind{}}})
	}
	for i := range counts {
		at := views[0]
		for _, v := range views[1:] {
			if counts[i].StepID != nil && *v.ID == *counts[i].StepID {
				at = v
			}
		}
		at.add(&counts[i])
	}
	if views[0].Total == 0 {
		views = views[1:]
	}
	return views
}
