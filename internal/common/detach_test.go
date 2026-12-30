package common

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDetachGetsAFreshDeadlineOfTheStoredLength(t *testing.T) {
	// The request's own deadline has already passed.
	parent, cancelParent := context.WithTimeout(WithRequestTimeout(context.Background(), 50*time.Millisecond), 0)
	defer cancelParent()

	start := time.Now()
	ctx, cancel := Detach(parent)
	defer cancel()
	if err := ctx.Err(); err != nil {
		t.Fatalf("detached context is done (%v), want it to outlive the request's deadline", err)
	}
	deadline, ok := ctx.Deadline()
	if !ok || deadline.Before(start.Add(50*time.Millisecond)) || deadline.After(time.Now().Add(50*time.Millisecond)) {
		t.Fatalf("deadline = %v (set: %v), want 50ms from Detach", deadline, ok)
	}
	select {
	case <-ctx.Done():
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Errorf("detached context ended with %v, want DeadlineExceeded", ctx.Err())
		}
	case <-time.After(2 * time.Second):
		t.Error("detached context did not end at its own deadline")
	}
}

func TestDetachWithoutStoredLengthHasNoDeadline(t *testing.T) {
	parent, cancelParent := context.WithTimeout(context.Background(), time.Minute)
	defer cancelParent()

	ctx, cancel := Detach(parent)
	defer cancel()
	if deadline, ok := ctx.Deadline(); ok {
		t.Errorf("deadline = %v, want none (no request timeout stored)", deadline)
	}
}

func TestDetachDoesNotInheritCancellation(t *testing.T) {
	type key struct{}
	parent, cancelParent := context.WithCancel(context.WithValue(WithRequestTimeout(context.Background(), time.Minute), key{}, "request-id"))

	ctx, cancel := Detach(parent)
	cancelParent()
	if err := ctx.Err(); err != nil {
		t.Errorf("detached context ended with the request (%v)", err)
	}
	if v := ctx.Value(key{}); v != "request-id" {
		t.Errorf("value = %v, want the request's values kept", v)
	}
	cancel()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Errorf("after cancel, Err = %v, want Canceled", ctx.Err())
	}
}
