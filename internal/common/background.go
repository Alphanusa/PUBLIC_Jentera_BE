package common

import (
	"sync"
	"time"

	"github.com/gofiber/fiber/v3/log"
)

// BackgroundWork counts goroutines that run outside a request and use the database:
// the work a request leaves behind (the auth module's emails) and the cleanup jobs.
// At shutdown cmd/api waits for them before it closes the database.
type BackgroundWork struct {
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

// Background is the BackgroundWork that cmd/api waits for at shutdown.
var Background = new(BackgroundWork)

// Go runs f in a new goroutine that Wait waits for. Once Wait has been called, f
// does not run: a request still running after the shutdown timeout must not start
// work that would find the database closed. The dropped work is logged as an error
// under what, the message its failures are logged under.
func (b *BackgroundWork) Go(what string, f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		log.Errorw(what, "error", "not started: the server is shutting down")
		return
	}
	b.wg.Go(f)
}

// Wait stops Go from starting more work, then waits until the work it started has
// returned, or until timeout has passed, and reports whether all of it returned.
// The closed flag and the WaitGroup's Add share one mutex, so no work is added
// while Wait waits.
func (b *BackgroundWork) Wait(timeout time.Duration) bool {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()

	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}
