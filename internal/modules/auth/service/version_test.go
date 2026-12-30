package service

import (
	"errors"
	"testing"
	"time"
)

func TestVersionCache(t *testing.T) {
	now := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	reads := 0
	db := struct {
		version int64
		err     error
	}{version: 41}
	v := newVersionCache(func() (int64, error) { reads++; return db.version, db.err }, 5*time.Second)
	v.now = func() time.Time { return now }

	expect := func(label string, wantVersion int64, wantReads int) {
		t.Helper()
		got, err := v.current()
		if err != nil || got != wantVersion || reads != wantReads {
			t.Errorf("%s: current() = %d, %v after %d reads; want %d after %d reads", label, got, err, reads, wantVersion, wantReads)
		}
	}

	expect("first call reads the database", 41, 1)
	db.version = 42
	now = now.Add(4 * time.Second)
	expect("within the TTL the cached version is used", 41, 1)
	now = now.Add(time.Second)
	expect("after the TTL the database is read again", 42, 2)

	db.version = 43
	v.invalidate()
	expect("invalidate forces a read", 43, 3)

	db.err = errors.New("connection refused")
	now = now.Add(6 * time.Second)
	expect("a failed read keeps the last version", 43, 4)
	expect("and waits another TTL before retrying", 43, 4)

	fresh := newVersionCache(func() (int64, error) { return 0, errors.New("connection refused") }, time.Second)
	if _, err := fresh.current(); err == nil {
		t.Error("no version read yet and the read fails: err = nil, want the error")
	}
}

func TestVersionCacheServesTheCachedVersionDuringARead(t *testing.T) {
	release := make(chan struct{})
	db := int64(1)
	v := newVersionCache(func() (int64, error) {
		if db > 1 {
			<-release // a slow read
		}
		return db, nil
	}, time.Second)
	now := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	v.now = func() time.Time { return now }

	if got, _ := v.current(); got != 1 {
		t.Fatalf("first read = %d, want 1", got)
	}
	db, now = 2, now.Add(2*time.Second)
	done := make(chan int64)
	go func() { got, _ := v.current(); done <- got }()

	// Wait until the goroutine is inside the slow read.
	for {
		v.mu.Lock()
		loading := v.loading
		v.mu.Unlock()
		if loading {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if got, _ := v.current(); got != 1 {
		t.Errorf("during the read: current() = %d, want the cached 1 without waiting", got)
	}
	v.invalidate() // a change lands while the read is in flight
	close(release)
	if got := <-done; got != 2 {
		t.Errorf("the reading request got %d, want 2", got)
	}
	db = 3
	if got, _ := v.current(); got != 3 {
		t.Errorf("after an invalidation during the read: current() = %d, want a new read (3)", got)
	}
}
