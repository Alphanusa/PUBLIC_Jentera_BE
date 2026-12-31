package repository

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/internal/common/pgtest"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
)

// What an AI does is counted in its activity by step, and the counts stay when the
// entries go.
func TestActivities(t *testing.T) {
	repo := New(pgtest.DB(t))
	svc := audit.New(repo)
	chat, server, hub := core.Ref{ID: core.NewID(), Name: "Desain"}, core.Ref{ID: core.NewID(), Name: "web-1"}, core.Ref{ID: core.NewID(), Name: "Penpot"}
	ctx := core.WithActor(t.Context(), core.Ref{ID: core.NewID(), Name: "Budi"})
	ctx = core.WithVia(ctx, core.Via{Connection: core.Ref{ID: core.NewID(), Name: "Claude"}, Chat: &chat})

	if a, err := svc.Latest(ctx, chat.ID); err != nil || a != nil {
		t.Fatalf("a new chat has the activity %+v (%v)", a, err)
	}
	ctx, err := svc.Begin(ctx, "  Membuat halaman\ndepan ")
	if err != nil {
		t.Fatal(err)
	}
	leader := *core.ViaFrom(ctx).Activity
	agent, err := svc.BeginAgent(ctx, "Kerjakan desainnya\nlalu lapor", "codex", &core.Ref{ID: core.NewID(), Name: "Desain"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.InSession(agent, *core.ViaFrom(agent).Activity, core.Ref{ID: core.NewID(), Name: "Codex"}); err != nil {
		t.Fatal(err)
	}
	id := *core.ViaFrom(agent).Activity
	navbar, err := svc.Step(agent, id, "bikin navbar", true)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := svc.Step(agent, id, "Bikin  Navbar", false); err != nil || again.ID != navbar.ID || again.Name != "bikin navbar" {
		t.Errorf("the same name gives the step %+v (%v), want the one that is there", again, err)
	}
	footer, err := svc.Step(agent, id, "bikin footer", false)
	if err != nil {
		t.Fatal(err)
	}
	via := svc.At(agent, core.ViaFrom(agent), &id)
	if via.Step == nil || *via.Step != navbar.ID {
		t.Errorf("the step now is %v, want the one that was set", via.Step)
	}
	agent = core.WithVia(agent, via)
	for range 3 {
		svc.Record(agent, audit.Entry{Action: "mcp.call", MCP: hub})
	}
	svc.Record(agent, audit.Entry{Action: "mcp.call", MCP: hub, Outcome: audit.Failed, Activity: &id, Step: &footer.ID})
	svc.Record(agent, audit.Entry{Action: "file.delete", Server: server})
	svc.Record(ctx, audit.Entry{Action: "file.read", Server: server})

	// Without an activity in ctx it goes to the last one of the chat itself.
	svc.Record(core.WithVia(t.Context(), core.Via{Connection: via.Connection, Chat: &chat}), audit.Entry{Action: "session.terminate"})

	p, err := repo.ActivityPage(t.Context(), audit.ActivityFilter{ChatID: chat.ID}, &types.PaginationQuery{})
	if err != nil || len(p.Items) != 2 || p.Items[0].ID != id || p.Items[1].ID != leader {
		t.Fatalf("activities = %+v (%v), want the agent and then the chat", p.Items, err)
	}
	if p, err := repo.ActivityPage(t.Context(), audit.ActivityFilter{ChatID: chat.ID, TopLevel: true}, &types.PaginationQuery{}); err != nil || len(p.Items) != 1 || p.Items[0].ID != leader {
		t.Errorf("top level = %+v (%v), want only the chat", p.Items, err)
	}
	counts, err := repo.Counts(t.Context(), []uuid.UUID{id, leader})
	if err != nil {
		t.Fatal(err)
	}
	a := audit.ViewActivity(&p.Items[0], counts)
	if a.Purpose != "Kerjakan desainnya" || a.Agent == nil || a.Agent.Provider != "codex" || a.Agent.Session.Name != "Codex" || a.Parent.Name != "Membuat halaman depan" || a.Step.Name != "bikin navbar" || !a.Open {
		t.Errorf("activity = %+v", a)
	}
	if a.Total != 5 || a.Failed != 1 || a.Notable != 2 || len(a.Summary) != 2 || a.Summary[0].Action != "mcp.call" || a.Summary[0].Total != 4 || a.Summary[0].MCP.Name != "Penpot" || a.Summary[1].Server.Name != "web-1" {
		t.Errorf("tally = %+v with %+v", a.Tally, a.Summary)
	}
	if l := audit.ViewActivity(&p.Items[1], counts); l.Total != 2 || l.Agent != nil {
		t.Errorf("the chat did %d things as %+v, want 2 by itself", l.Total, l.Agent)
	}
	steps, err := repo.Steps(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if v := audit.ViewSteps(steps, counts[:0]); len(v) != 2 || v[0].Name != "bikin navbar" {
		t.Errorf("steps = %+v", v)
	}
	mine := slices.DeleteFunc(slices.Clone(counts), func(c audit.Count) bool { return c.ActivityID != id })
	if v := audit.ViewSteps(steps, mine); len(v) != 2 || v[0].Total != 4 || v[1].Total != 1 || v[1].Failed != 1 {
		t.Errorf("steps = %+v", v)
	}

	in := func(f audit.Filter) int { return page(t, repo, f, types.PaginationQuery{}).Meta.TotalCount }
	if in(audit.Filter{ActivityID: id}) != 5 || in(audit.Filter{StepID: footer.ID}) != 1 || in(audit.Filter{ActivityID: id, MCPID: hub.ID}) != 4 || in(audit.Filter{ActivityID: id, Notable: true}) != 2 || in(audit.Filter{ActivityID: id, NoStep: true}) != 0 || in(audit.Filter{ActivityID: leader, NoStep: true}) != 2 {
		t.Error("the filters of the entries do not find them")
	}
	// A purpose ends the one before.
	if _, err := svc.Begin(ctx, "Yang lain"); err != nil {
		t.Fatal(err)
	}
	if old, err := svc.Activity(ctx, leader); err != nil || old.EndedAt == nil {
		t.Errorf("the activity before is %+v (%v), want it ended", old, err)
	}

	if _, err := repo.DeleteDetails(t.Context(), at(time.Minute), []string{"mcp.call", "file.read"}, 1); err != nil {
		t.Fatal(err)
	}
	if n := in(audit.Filter{ActivityID: id}); n != 2 {
		t.Errorf("%d entries left, want the failed and the notable one", n)
	}
	if after, err := repo.Counts(t.Context(), []uuid.UUID{id}); err != nil || len(after) != 3 {
		t.Errorf("counts = %+v (%v), want them as before", after, err)
	}
	if _, err := repo.DeleteBefore(t.Context(), at(time.Minute), 100); err != nil {
		t.Fatal(err)
	}
	if after, err := repo.Counts(t.Context(), []uuid.UUID{id, leader}); err != nil || len(after) != 0 {
		t.Errorf("counts = %+v (%v), want them gone with the activity", after, err)
	}
}
