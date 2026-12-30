package common

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3/log"
	"github.com/redis/go-redis/v9"
)

// CacheProvider is the interface that all cache backends must implement. Every
// operation takes the caller's context (in a handler, c.Context()), so a cache call
// stops when the request's deadline passes.
type CacheProvider interface {
	Set(ctx context.Context, key string, value interface{}, expiration time.Duration) error
	Get(ctx context.Context, key string) (string, error)
	Delete(ctx context.Context, key string) error
	// Incr atomically increments the counter at key and returns the new value. The
	// first increment starts a fixed window: the key expires `window` after it.
	Incr(ctx context.Context, key string, window time.Duration) (int64, error)
	// Ping reports whether the cache answers; the readiness probe calls it.
	Ping(ctx context.Context) error
	// Close releases the provider's connections at shutdown.
	Close() error
}

// ErrCacheMiss is returned when a key is not found in cache.
var ErrCacheMiss = fmt.Errorf("cache: key not found")

// NewCache returns the cache provider chosen by the CACHE_PROVIDER env var.
//   - "redis" → uses Redis (requires REDIS_* env vars)
//   - "memory" (default) → uses in-memory sync.Map
//
// cmd/api refuses any other value at start (ValidateCacheProvider).
func NewCache() CacheProvider {
	switch ENV.CACHE_PROVIDER {
	case "redis":
		log.Info("Cache provider: Redis")
		return newRedisCache()
	default:
		log.Info("Cache provider: Memory")
		return newMemoryCache()
	}
}

// ──────────────────────────────────────────────
// Redis Cache
// ──────────────────────────────────────────────

type redisCache struct {
	client *redis.Client
}

func newRedisCache() *redisCache {
	client := redis.NewClient(&redis.Options{
		Addr:     ENV.REDIS_HOST + ":" + ENV.REDIS_PORT,
		Password: ENV.REDIS_PASSWORD,
		DB:       ENV.REDIS_DB,
		// Without this go-redis ignores the deadline of the context it is given and
		// waits for its own read timeout instead.
		ContextTimeoutEnabled: true,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := client.Ping(ctx).Result(); err != nil {
		log.Error("Failed to connect to Redis: ", err)
		panic(err)
	}
	log.Info("Redis connected successfully")

	return &redisCache{client: client}
}

func (r *redisCache) Set(ctx context.Context, key string, value interface{}, expiration time.Duration) error {
	return r.client.Set(ctx, key, value, expiration).Err()
}

func (r *redisCache) Get(ctx context.Context, key string) (string, error) {
	result, err := r.client.Get(ctx, key).Result()
	if err == redis.Nil {
		return "", ErrCacheMiss
	}
	return result, err
}

func (r *redisCache) Delete(ctx context.Context, key string) error {
	return r.client.Del(ctx, key).Err()
}

func (r *redisCache) Ping(ctx context.Context) error {
	return r.client.Ping(ctx).Err()
}

func (r *redisCache) Close() error {
	return r.client.Close()
}

func (r *redisCache) Incr(ctx context.Context, key string, window time.Duration) (int64, error) {
	// MULTI/EXEC: SET NX creates the key with its TTL only on the first hit, so the
	// TTL is always present even if the process dies between the two commands.
	pipe := r.client.TxPipeline()
	pipe.SetNX(ctx, key, 0, window)
	incr := pipe.Incr(ctx, key)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, err
	}
	return incr.Val(), nil
}

// ──────────────────────────────────────────────
// Memory Cache (in-process, for dev / single-instance)
// ──────────────────────────────────────────────

type memoryCacheItem struct {
	value     string
	expiresAt time.Time
}

type memoryCache struct {
	data sync.Map
	// incrMu serializes Incr so concurrent increments of one key are not lost.
	incrMu sync.Mutex
}

func newMemoryCache() *memoryCache {
	mc := &memoryCache{}
	// Background goroutine to clean expired items every minute
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			mc.cleanup()
		}
	}()
	return mc
}

func (m *memoryCache) Set(_ context.Context, key string, value interface{}, expiration time.Duration) error {
	var expiresAt time.Time
	if expiration > 0 {
		expiresAt = time.Now().Add(expiration)
	}
	m.data.Store(key, memoryCacheItem{
		value:     fmt.Sprintf("%v", value),
		expiresAt: expiresAt,
	})
	return nil
}

func (m *memoryCache) Get(_ context.Context, key string) (string, error) {
	raw, ok := m.data.Load(key)
	if !ok {
		return "", ErrCacheMiss
	}
	item := raw.(memoryCacheItem)
	if !item.expiresAt.IsZero() && time.Now().After(item.expiresAt) {
		m.data.Delete(key)
		return "", ErrCacheMiss
	}
	return item.value, nil
}

func (m *memoryCache) Delete(_ context.Context, key string) error {
	m.data.Delete(key)
	return nil
}

// Ping always succeeds: the memory cache lives in the process.
func (m *memoryCache) Ping(_ context.Context) error { return nil }

// Close does nothing: the memory cache holds no connections.
func (m *memoryCache) Close() error { return nil }

func (m *memoryCache) Incr(_ context.Context, key string, window time.Duration) (int64, error) {
	m.incrMu.Lock()
	defer m.incrMu.Unlock()

	now := time.Now()
	count := int64(0)
	expiresAt := now.Add(window)
	if raw, ok := m.data.Load(key); ok {
		item := raw.(memoryCacheItem)
		if item.expiresAt.IsZero() || now.Before(item.expiresAt) {
			n, err := strconv.ParseInt(item.value, 10, 64)
			if err != nil {
				return 0, err
			}
			count = n
			expiresAt = item.expiresAt
		}
	}
	count++
	m.data.Store(key, memoryCacheItem{value: strconv.FormatInt(count, 10), expiresAt: expiresAt})
	return count, nil
}

func (m *memoryCache) cleanup() {
	now := time.Now()
	m.data.Range(func(key, value interface{}) bool {
		item := value.(memoryCacheItem)
		if !item.expiresAt.IsZero() && now.After(item.expiresAt) {
			m.data.Delete(key)
		}
		return true
	})
}
