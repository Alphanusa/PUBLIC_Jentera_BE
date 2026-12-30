package common

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestBackgroundWorkWaitsForTheWork(t *testing.T) {
	b := new(BackgroundWork)
	release, finished := make(chan struct{}), make(chan struct{})
	b.Go("test work failed", func() {
		<-release
		close(finished)
	})
	if b.Wait(20 * time.Millisecond) {
		t.Fatal("Wait returned true while the work was still running")
	}
	close(release)
	if !b.Wait(5 * time.Second) {
		t.Fatal("Wait timed out after the work was released")
	}
	select {
	case <-finished:
	default:
		t.Error("Wait returned before the work finished")
	}
}

// A request still running after the shutdown timeout may start work while Wait
// waits or after it returned. That work must not run (the database is about to
// close), and adding it to the WaitGroup during Wait would panic.
func TestBackgroundWorkDropsWorkAfterWait(t *testing.T) {
	var buf bytes.Buffer
	InitLogger()
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })

	b := new(BackgroundWork)
	release := make(chan struct{})
	b.Go("first work failed", func() { <-release })
	waited := make(chan bool)
	go func() { waited <- b.Wait(5 * time.Second) }()
	for closed := false; !closed; time.Sleep(time.Millisecond) { // Wait has closed b
		b.mu.Lock()
		closed = b.closed
		b.mu.Unlock()
	}

	ran := make(chan struct{}, 2)
	b.Go("Password reset email failed", func() { ran <- struct{}{} }) // during Wait
	close(release)
	if !<-waited {
		t.Fatal("Wait timed out")
	}
	b.Go("Password reset email failed", func() { ran <- struct{}{} }) // after Wait
	time.Sleep(20 * time.Millisecond)
	if len(ran) != 0 {
		t.Errorf("%d pieces of work ran after Wait was called, want none", len(ran))
	}
	dropped := 0
	for line := range strings.Lines(buf.String()) {
		if strings.Contains(line, `level=ERROR msg="Password reset email failed"`) &&
			strings.Contains(line, `error="not started: the server is shutting down"`) {
			dropped++
		}
	}
	if dropped != 2 {
		t.Errorf("log %q has %d lines about dropped work, want 2", buf.String(), dropped)
	}
}
