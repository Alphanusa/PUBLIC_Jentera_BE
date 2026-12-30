package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"template/internal/common"
	repository "template/internal/modules/audit/repository"

	"github.com/google/uuid"
)

// fakeRepo keeps the entries it is given, with the context each was written
// with, or fails with err. DeleteBefore sends its cutoff and batch to deletes.
type fakeRepo struct {
	Repository
	entries   []repository.Log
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

func (f *fakeRepo) Create(ctx context.Context, log *repository.Log) error {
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
	ctx := common.WithRequestInfo(t.Context(), common.RequestInfo{IP: "198.51.100.7", UserAgent: "e2e-agent/1.0", RequestID: "req-1"})
	ctx = common.WithRequestTimeout(ctx, time.Minute)
	ctx, cancel := context.WithTimeout(ctx, 0)
	t.Cleanup(cancel)
	return ctx
}

func TestRecordWritesTheRequestAndDetails(t *testing.T) {
	repo := &fakeRepo{}
	s := New(repo)
	actor := uuid.New()

	s.Record(requestContext(t), "auth.login_failed", actor, uuid.Nil, map[string]any{"email": "budi@example.com"})
	s.Record(requestContext(t), "auth.logout_all", actor, actor, nil)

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
	if got.Action != "auth.login_failed" || got.ActorID == nil || *got.ActorID != actor || got.TargetID != nil {
		t.Errorf("entry = %s actor %v target %v, want auth.login_failed by %v with no target", got.Action, got.ActorID, got.TargetID, actor)
	}
	if got.IP != "198.51.100.7" || got.UserAgent != "e2e-agent/1.0" || got.RequestID != "req-1" {
		t.Errorf("request = %q %q %q, want the IP, user agent, and request ID of the context", got.IP, got.UserAgent, got.RequestID)
	}
	if string(got.Details) != `{"email":"budi@example.com"}` {
		t.Errorf("details = %s, want the email", got.Details)
	}
	if got := repo.entries[1]; string(got.Details) != `{}` || got.TargetID == nil || *got.TargetID != actor {
		t.Errorf("no details: details = %s target %v, want {} and the target", got.Details, got.TargetID)
	}
}

// A failed write does not fail the action, and the whole entry goes to the log.
func TestRecordLogsTheEntryOfAFailedWrite(t *testing.T) {
	var buf bytes.Buffer
	common.InitLogger()
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })

	s := New(&fakeRepo{err: errors.New("database is down")})
	actor := uuid.New()
	s.Record(requestContext(t), "auth.login_failed", actor, uuid.Nil, map[string]any{"reason": "wrong_password"})

	line := buf.String()
	for _, want := range []string{
		"level=ERROR", `msg="Writing the audit log failed; the entry is in this line"`, `error="database is down"`,
		"created_at=", "action=auth.login_failed", "actor_id=" + actor.String(), "target_id=<nil>",
		"ip=198.51.100.7", "user_agent=e2e-agent/1.0", "request_id=req-1", `details="{\"reason\":\"wrong_password\"}"`,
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
		New(repo).StartCleanup(ctx, time.Hour, days)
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
	saved := common.Background
	common.Background = new(common.BackgroundWork)
	t.Cleanup(func() { common.Background = saved })

	repo := &fakeRepo{deletes: make(chan deleteCall)} // DeleteBefore waits to be received
	ctx, cancel := context.WithCancel(t.Context())
	New(repo).StartCleanup(ctx, time.Hour, 30)
	cancel()
	if common.Background.Wait(20 * time.Millisecond) {
		t.Fatal("Wait returned true while a cleanup round was running")
	}
	<-repo.deletes // the round ends
	if !common.Background.Wait(5 * time.Second) {
		t.Fatal("Wait timed out after the cleanup round ended")
	}
}
