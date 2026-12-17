package cache

import (
	"context"
	"sync"
	"time"
)

type entry[T any] struct {
	val     T
	expires time.Time
}

type flight[T any] struct {
	done chan struct{}
	val  T
	err  error
}

// Options configures a TTLSingleflight cache.
type Options[T any] struct {
	// MaxEntries bounds stored entries by purging expired items first and then
	// evicting the earliest-expiring entry. Non-positive values disable eviction.
	MaxEntries int
	// DetachedTimeout, when positive, runs singleflight loaders under
	// context.WithTimeout(context.WithoutCancel(ctx), DetachedTimeout) so one
	// waiter's cancellation or short deadline cannot abort a shared load.
	DetachedTimeout time.Duration
	// Clone, when set, copies cached values returned to callers so mutations do
	// not leak back into the cache.
	Clone func(T) T
}

// TTLSingleflight stores values with per-entry TTLs and deduplicates concurrent
// loads for the same key.
type TTLSingleflight[T any] struct {
	mu      sync.Mutex
	entries map[string]entry[T]
	flights map[string]*flight[T]
	opts    Options[T]
}

// NewTTLSingleflight constructs a bounded, concurrency-safe TTL singleflight cache.
func NewTTLSingleflight[T any](opts Options[T]) *TTLSingleflight[T] {
	return &TTLSingleflight[T]{
		entries: make(map[string]entry[T]),
		flights: make(map[string]*flight[T]),
		opts:    opts,
	}
}

func (c *TTLSingleflight[T]) cloneValue(v T) T {
	if c.opts.Clone != nil {
		return c.opts.Clone(v)
	}
	return v
}

// Get returns the cached value for key if present and unexpired.
func (c *TTLSingleflight[T]) Get(key string) (T, bool) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		var zero T
		return zero, false
	}
	if !now.Before(e.expires) {
		delete(c.entries, key)
		var zero T
		return zero, false
	}
	return c.cloneValue(e.val), true
}

// Set stores val under key for ttl, purging expired entries and evicting the
// earliest-expiring entry when MaxEntries is reached.
func (c *TTLSingleflight[T]) Set(key string, val T, ttl time.Duration) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]entry[T])
	}
	for k, e := range c.entries {
		if !now.Before(e.expires) {
			delete(c.entries, k)
		}
	}
	if c.opts.MaxEntries > 0 {
		if _, exists := c.entries[key]; !exists && len(c.entries) >= c.opts.MaxEntries {
			var oldestKey string
			var oldestExp time.Time
			for k, e := range c.entries {
				if oldestKey == "" || e.expires.Before(oldestExp) {
					oldestKey = k
					oldestExp = e.expires
				}
			}
			if oldestKey != "" {
				delete(c.entries, oldestKey)
			}
		}
	}
	c.entries[key] = entry[T]{
		val:     c.cloneValue(val),
		expires: now.Add(ttl),
	}
}

// Len returns the number of currently stored entries (including not-yet-purged expired items).
func (c *TTLSingleflight[T]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// GetOrLoad returns a fresh cached value or coalesces concurrent misses into a
// single load invocation. Errors are not cached.
func (c *TTLSingleflight[T]) GetOrLoad(ctx context.Context, key string, ttl time.Duration, load func(context.Context) (T, error)) (T, error) {
	now := time.Now()
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]entry[T])
	}
	if e, ok := c.entries[key]; ok {
		if now.Before(e.expires) {
			val := c.cloneValue(e.val)
			c.mu.Unlock()
			return val, nil
		}
		delete(c.entries, key)
	}
	if c.flights == nil {
		c.flights = make(map[string]*flight[T])
	}
	fl, inFlight := c.flights[key]
	if !inFlight {
		fl = &flight[T]{done: make(chan struct{})}
		c.flights[key] = fl
		c.mu.Unlock()

		go func() {
			loadCtx := ctx
			if loadCtx == nil {
				loadCtx = context.Background()
			}
			var cancel context.CancelFunc
			if c.opts.DetachedTimeout > 0 {
				loadCtx, cancel = context.WithTimeout(context.WithoutCancel(loadCtx), c.opts.DetachedTimeout)
				defer cancel()
			}
			val, err := load(loadCtx)
			if err == nil {
				c.Set(key, val, ttl)
			}
			c.mu.Lock()
			fl.val = val
			fl.err = err
			delete(c.flights, key)
			c.mu.Unlock()
			close(fl.done)
		}()
	} else {
		c.mu.Unlock()
	}

	var doneCh <-chan struct{}
	if ctx != nil {
		doneCh = ctx.Done()
	}
	select {
	case <-fl.done:
		if fl.err != nil {
			var zero T
			return zero, fl.err
		}
		return c.cloneValue(fl.val), nil
	case <-doneCh:
		var zero T
		return zero, ctx.Err()
	}
}
