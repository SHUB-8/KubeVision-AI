package cache

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTTLSingleflightBoundedAndExpires(t *testing.T) {
	c := NewTTLSingleflight[string](Options[string]{MaxEntries: 4})
	c.Set("expired", "old", -time.Second)
	if _, ok := c.Get("expired"); ok {
		t.Fatal("expected expired entry to miss")
	}

	for i := range 10 {
		c.Set(fmt.Sprintf("k-%d", i), "v", time.Minute)
	}
	if c.Len() > 4 {
		t.Fatalf("Len() = %d, want <= 4", c.Len())
	}
}

func TestTTLSingleflightCoalescesConcurrentMisses(t *testing.T) {
	c := NewTTLSingleflight[int](Options[int]{})
	var calls atomic.Int32
	gate := make(chan struct{})

	var wg sync.WaitGroup
	results := make([]int, 5)
	for i := range 5 {
		wg.Go(func() {
			v, err := c.GetOrLoad(context.Background(), "k", time.Minute, func(context.Context) (int, error) {
				calls.Add(1)
				<-gate
				return 42, nil
			})
			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			results[i] = v
		})
	}
	time.Sleep(15 * time.Millisecond)
	close(gate)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("expected 1 coalesced load call, got %d", calls.Load())
	}
	for i, v := range results {
		if v != 42 {
			t.Fatalf("results[%d] = %d, want 42", i, v)
		}
	}
}

func TestTTLSingleflightDetachedTimeoutProtectsSecondWaiter(t *testing.T) {
	c := NewTTLSingleflight[string](Options[string]{DetachedTimeout: 2 * time.Second})
	started := make(chan struct{})
	release := make(chan struct{})

	shortCtx, cancelShort := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelShort()

	var wg sync.WaitGroup
	var err1, err2 error
	var val2 string

	wg.Go(func() {
		_, err1 = c.GetOrLoad(shortCtx, "item", time.Minute, func(fetchCtx context.Context) (string, error) {
			close(started)
			<-release
			if fetchCtx.Err() != nil {
				return "", fetchCtx.Err()
			}
			return "ok", nil
		})
	})

	<-started
	wg.Go(func() {
		val2, err2 = c.GetOrLoad(context.Background(), "item", time.Minute, func(context.Context) (string, error) {
			return "unexpected-second-load", nil
		})
	})

	time.Sleep(40 * time.Millisecond)
	close(release)
	wg.Wait()

	if !errors.Is(err1, context.DeadlineExceeded) {
		t.Fatalf("expected caller 1 deadline exceeded, got %v", err1)
	}
	if err2 != nil || val2 != "ok" {
		t.Fatalf("expected caller 2 to succeed cleanly, got val=%q err=%v", val2, err2)
	}
}
