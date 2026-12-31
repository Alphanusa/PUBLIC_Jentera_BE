package audit

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/alphanusa/public_jentera_be/core"

	"github.com/google/uuid"
)

// fakeRepo keeps the entries it is given, with the context each was written
// with, or fails with err. DeleteBefore sends its cutoff and batch to deletes.
type fakeRepo struct {
	Repository
	entries   []Log
	counts    []Count
	ctxErrs   []error
	deadlines []time.Duration // left on each write's context
	err       error
	deletes   chan deleteCall
}

type deleteCall struct {
	before time.Time
	batch  int
}

func (f *fakeRepo) DeleteBefore(_ context.Context, before time.Time, batch int) (int64, error) {
	f.deletes <- deleteCall{before, batch}
	return 3, f.err
}

func (f *fakeRepo) Create(ctx context.Context, log *Log, count *Count) error {
	if count != nil {
		f.counts = append(f.counts, *count)
	}
	f.ctxErrs = append(f.ctxErrs, ctx.Err())
	deadline, _ := ctx.Deadline()
	f.deadlines = append(f.deadlines, time.Until(deadline))
	if f.err != nil {
		return f.err
	}
	f.entries = append(f.entries, *log)
	return nil
}

// requestContext is the context of a request that has already timed out.
func requestContext(t *testing.T) context.Context {
	ctx := core.WithRequestInfo(t.Context(), core.RequestInfo{IP: "198.51.100.7", UserAgent: "e2e-agent/1.0", RequestID: "req-1"})
	ctx, cancel := context.WithTimeout(ctx, 0)
	t.Cleanup(cancel)
	return ctx
}

func TestRecordWritesTheRequestAndDetails(t *testing.T) {
	repo := &fakeRepo{}
	s := New(repo)
	actor, server := uuid.New(), uuid.New()

	s.Record(core.WithActor(requestContext(t), core.Ref{ID: actor, Name: "Budi"}), Entry{Action: "session.create", Server: core.Ref{ID: server, Name: "web-1"}, Details: map[string]any{"purpose": "cek disk"}})
	s.Record(requestContext(t), Entry{Action: "auth.login", Outcome: Failed})

	if len(repo.entries) != 2 {
		t.Fatalf("wrote %d entries, want 2", len(repo.entries))
	}
	for i, err := range repo.ctxErrs {
		if err != nil {
			t.Errorf("entry %d was written with a done context (%v), want one detached from the timed-out request", i, err)
		}
		// The request's timeout is a minute; the write gets its own short one.
		if left := repo.deadlines[i]; left <= 0 || left > writeTimeout {
			t.Errorf("entry %d was written with %v left, want at most %v", i, left, writeTimeout)
		}
	}
	got := repo.entries[0]
	if got.Action != "session.create" || got.Outcome != Success || got.ActorID == nil || *got.ActorID != actor || *got.ActorName != "Budi" ||
		got.ServerID == nil || *got.ServerID != server || got.SessionID != nil {
		t.Errorf("entry = %+v, want a successful session.create by %v on %v without a session", got, actor, server)
	}
	if got.IP != "198.51.100.7" || got.UserAgent != "e2e-agent/1.0" || got.RequestID != "req-1" {
		t.Errorf("request = %q %q %q, want the IP, user agent, and request ID of the context", got.IP, got.UserAgent, got.RequestID)
	}
	if string(got.Details) != `{"purpose":"cek disk"}` {
		t.Errorf("details = %s, want the purpose", got.Details)
	}
	if got := repo.entries[1]; string(got.Details) != `{}` || got.Outcome != Failed || got.ActorID != nil || got.ServerID != nil {
		t.Errorf("second entry = %+v, want a failed one with {} and nobody", got)
	}
}

// A failed write does not fail the action, and the whole entry goes to the log.
func TestRecordLogsTheEntryOfAFailedWrite(t *testing.T) {
	var buf bytes.Buffer
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })

	s := New(&fakeRepo{err: errors.New("database is down")})
	actor := uuid.New()
	s.Record(core.WithActor(requestContext(t), core.Ref{ID: actor}), Entry{Action: "sudo.deny", Details: map[string]any{"command": "id"}})

	line := buf.String()
	for _, want := range []string{
		"level=ERROR", `msg="Writing the audit log failed; the entry is in this line"`, `error="database is down"`,
		`\"action\":\"sudo.deny\"`, actor.String(), "user_agent=e2e-agent/1.0", `\"command\":\"id\"`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("log %q does not contain %q", line, want)
		}
	}
}

func TestCleanupDeletesEntriesOlderThanTheRetention(t *testing.T) {
	for _, days := range []int{30, 36500} {
		repo := &fakeRepo{deletes: make(chan deleteCall, 10)}
		ctx, cancel := context.WithCancel(t.Context())

		start := time.Now()
		New(repo).StartCleanup(ctx, time.Hour, days, 0)
		// The first round does not wait for the interval.
		select {
		case call := <-repo.deletes:
			if want := start.AddDate(0, 0, -days); call.before.Before(want) || call.before.After(want.Add(5*time.Second)) || call.batch != cleanupBatch {
				t.Errorf("%d days: deleted entries before %v in batches of %d, want before %v in batches of %d", days, call.before, call.batch, want, cleanupBatch)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no delete within 5 seconds")
		}
		cancel()
	}
}

// At shutdown cmd/api cancels the cleanup, then waits for the round in progress
// before it closes the database, so the round's query does not hit a closed pool.
func TestShutdownWaitsForTheCleanupRound(t *testing.T) {
	// A BackgroundWork of the test's own: after Wait it starts nothing more.
	saved := core.Background
	core.Background = new(core.BackgroundWork)
	t.Cleanup(func() { core.Background = saved })

	repo := &fakeRepo{deletes: make(chan deleteCall)} // DeleteBefore waits to be received
	ctx, cancel := context.WithCancel(t.Context())
	New(repo).StartCleanup(ctx, time.Hour, 30, 0)
	cancel()
	if core.Background.Wait(20 * time.Millisecond) {
		t.Fatal("Wait returned true while a cleanup round was running")
	}
	<-repo.deletes // the round ends
	if !core.Background.Wait(5 * time.Second) {
		t.Fatal("Wait timed out after the cleanup round ended")
	}
}
