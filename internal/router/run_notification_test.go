package router

import (
	"context"
	"testing"
	"time"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/ai"
	pushservice "github.com/alphanusa/public_jentera_be/internal/modules/push/service"
)

func TestNotifyRun(t *testing.T) {
	stopped, broke, session, task, now := ai.Interrupted, "API Error: 500", core.NewID(), core.NewID(), time.Now()
	for name, test := range map[string]struct {
		run  ai.RunRecord
		want string
	}{
		"before the first prompt":   {ai.RunRecord{State: ai.Idle}, ""},
		"working":                   {ai.RunRecord{State: ai.Working, Turns: 1}, ""},
		"a turn ended":              {ai.RunRecord{State: ai.Idle, Turns: 1}, "agent_done Agent selesai"},
		"a person stopped it":       {ai.RunRecord{State: ai.Idle, Turns: 1, Problem: &stopped}, ""},
		"a turn failed":             {ai.RunRecord{State: ai.Idle, Turns: 1, Problem: &broke}, "agent_failed Agent berhenti karena gagal"},
		"the program failed":        {ai.RunRecord{State: ai.Failed, EndedAt: &now}, "agent_failed Agent berhenti karena gagal"},
		"a question":                {ai.RunRecord{State: ai.WaitingInput, Turns: 1}, "agent_waiting Agent menunggu jawaban"},
		"the program was closed":    {ai.RunRecord{State: ai.Finished, Turns: 1, EndedAt: &now}, ""},
		"of a task, which tells it": {ai.RunRecord{State: ai.Idle, Turns: 1, TaskID: &task}, ""},
	} {
		test.run.SessionID = &session
		got := ""
		notifyRun(context.Background(), setup{notify: func(_ context.Context, n pushservice.Notification) { got = n.Kind + " " + n.Title }}, &test.run)
		if got != test.want {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
}
