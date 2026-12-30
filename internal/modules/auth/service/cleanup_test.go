package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// cleanupRepo reports each delete on calls; the grants delete fails with err.
type cleanupRepo struct {
	*fakeRepo
	calls chan string
	err   error
}

func (r *cleanupRepo) DeleteExpiredGrants(context.Context) (int64, error) {
	r.calls <- "grants"
	return 2, r.err
}

type cleanupTokens struct {
	TokenRepository
	calls chan string
}

// DeleteSpentEmailTokens reports "tokens", or "tokens kept for <wait>" when used
// tokens are not kept as long as the one-link-per-minute rule counts them.
func (t cleanupTokens) DeleteSpentEmailTokens(_ context.Context, wait time.Duration) (int64, error) {
	if wait != linkInterval {
		t.calls <- "tokens kept for " + wait.String()
		return 0, nil
	}
	t.calls <- "tokens"
	return 3, nil
}

type cleanupSessions struct {
	SessionRepository
	calls chan string
}

func (s cleanupSessions) DeleteExpiredSessions(context.Context) (int64, error) {
	s.calls <- "sessions"
	return 4, nil
}

func newCleanupService(err error) (*Service, chan string) {
	calls := make(chan string, 100)
	base, _ := newFakeRepo()
	repo := &cleanupRepo{fakeRepo: base, calls: calls, err: err}
	return New(nil, cleanupSessions{calls: calls}, cleanupTokens{calls: calls}, NewPermissions(repo, fakeUsers{}, nil, testCatalog, time.Hour), nil, nil, nil, Config{}), calls
}

// nextCalls waits for the n next deletes the cleanup makes.
func nextCalls(t *testing.T, calls chan string, n int) []string {
	t.Helper()
	out := make([]string, n)
	for i := range out {
		out[i] = nextCall(t, calls)
	}
	return out
}

// nextCall waits for the next delete the cleanup makes.
func nextCall(t *testing.T, calls chan string) string {
	t.Helper()
	select {
	case call := <-calls:
		return call
	case <-time.After(5 * time.Second):
		t.Fatal("no delete within 5 seconds")
		return ""
	}
}

func TestCleanupRunsAtStartThenEveryInterval(t *testing.T) {
	s, calls := newCleanupService(nil)
	ctx, cancel := context.WithCancel(t.Context())

	// The first round does not wait for the interval.
	s.StartCleanup(ctx, time.Hour)
	if got := nextCalls(t, calls, 3); !slices.Equal(got, []string{"grants", "tokens", "sessions"}) {
		t.Errorf("first round deleted %v, want grants, tokens, and sessions", got)
	}
	cancel()

	s, calls = newCleanupService(nil)
	ctx, cancel = context.WithCancel(t.Context())
	s.StartCleanup(ctx, 10*time.Millisecond)
	for range 3 { // rounds
		nextCalls(t, calls, 3)
	}
	cancel()
	// A round that had already started may still finish; after that, none.
	time.Sleep(50 * time.Millisecond)
	for len(calls) > 0 {
		<-calls
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(calls); n > 0 {
		t.Errorf("%d deletes after ctx was cancelled", n)
	}
}

func TestCleanupGoesOnWhenTheGrantsFail(t *testing.T) {
	s, calls := newCleanupService(errors.New("database is down"))
	s.cleanup(t.Context())
	if got := nextCalls(t, calls, 3); !slices.Equal(got, []string{"grants", "tokens", "sessions"}) {
		t.Errorf("deleted %v, want grants, then tokens and sessions despite the failure", got)
	}
}
