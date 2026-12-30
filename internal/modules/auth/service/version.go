package service

import (
	"sync"
	"time"

	"github.com/gofiber/fiber/v3/log"
)

// versionCache keeps the permission version in memory and re-reads it at most
// once per ttl, so checking a request costs no database round trip.
type versionCache struct {
	load func() (int64, error)
	ttl  time.Duration
	now  func() time.Time

	mu         sync.Mutex
	version    int64
	readAt     time.Time
	loading    bool
	generation int // counts invalidations, so a read that began before one is not trusted
}

func newVersionCache(load func() (int64, error), ttl time.Duration) *versionCache {
	return &versionCache{load: load, ttl: ttl, now: time.Now}
}

// current returns the cached version and re-reads it when it is older than ttl.
// One request does the read while the others keep using the cached version, so a
// slow database does not hold up every request. When the read fails, the last
// known version is kept and read again after another ttl: a database outage does
// not log everyone out, but a permission change made during it only takes effect
// once the version can be read again. The error is only returned when no version
// has been read yet.
func (v *versionCache) current() (int64, error) {
	v.mu.Lock()
	if v.version != 0 && (v.loading || v.now().Sub(v.readAt) < v.ttl) {
		version := v.version
		v.mu.Unlock()
		return version, nil
	}
	first := v.version == 0
	v.loading = true
	generation := v.generation
	if !first {
		// Others serve the cached version meanwhile; with none yet, they wait.
		v.mu.Unlock()
	}

	version, err := v.load()

	if !first {
		v.mu.Lock()
	}
	defer v.mu.Unlock()
	v.loading = false
	v.readAt = v.now()
	if v.generation != generation {
		// Invalidated while reading: the version read may predate the change.
		v.readAt = time.Time{}
	}
	if err != nil {
		if first {
			return 0, err
		}
		log.Warnw("Read permission version failed, keeping the last one", "version", v.version, "error", err)
		return v.version, nil
	}
	v.version = version
	return version, nil
}

// invalidate makes the next current read the database, so this instance sees its
// own changes at once instead of after ttl.
func (v *versionCache) invalidate() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.readAt = time.Time{}
	v.generation++
}
