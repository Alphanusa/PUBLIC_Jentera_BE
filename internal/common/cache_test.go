package common

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestMemoryCacheIncrIsAtomic(t *testing.T) {
	c := newMemoryCache()
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Incr(context.Background(), "k", time.Minute); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	n, err := c.Incr(context.Background(), "k", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if n != 101 {
		t.Fatalf("after 100 concurrent increments the next value = %d, want 101", n)
	}
}

func TestMemoryCacheIncrWindowIsFixed(t *testing.T) {
	c := newMemoryCache()
	if n, _ := c.Incr(context.Background(), "k", 50*time.Millisecond); n != 1 {
		t.Fatalf("first Incr = %d, want 1", n)
	}
	time.Sleep(30 * time.Millisecond)
	// A hit inside the window must not extend it.
	if n, _ := c.Incr(context.Background(), "k", 50*time.Millisecond); n != 2 {
		t.Fatalf("second Incr = %d, want 2", n)
	}
	time.Sleep(30 * time.Millisecond)
	if n, _ := c.Incr(context.Background(), "k", 50*time.Millisecond); n != 1 {
		t.Fatalf("Incr after the window = %d, want 1 (window restarted)", n)
	}
}
