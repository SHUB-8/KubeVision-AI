package storage

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

type memEntry struct {
	data      []byte
	expiresAt time.Time
}

type memoryBackend struct {
	mu      sync.RWMutex
	entries map[string]memEntry
}

// NewMemoryStore creates an in-memory Store implementing the same domain,
// prefix-scan, and TTL semantics as the BadgerDB-backed Store for tests.
func NewMemoryStore() *Store {
	return &Store{
		backend: &memoryBackend{
			entries: make(map[string]memEntry),
		},
	}
}

func (m *memoryBackend) close() error {
	return nil
}

func (m *memoryBackend) set(key string, val []byte, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	m.entries[key] = memEntry{
		data:      append([]byte(nil), val...),
		expiresAt: exp,
	}
	return nil
}

func (m *memoryBackend) setBatch(items []batchEntry) error {
	if len(items) == 0 {
		return nil
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range items {
		var exp time.Time
		if it.ttl > 0 {
			exp = now.Add(it.ttl)
		}
		m.entries[it.key] = memEntry{
			data:      append([]byte(nil), it.val...),
			expiresAt: exp,
		}
	}
	return nil
}

func (m *memoryBackend) get(key string) ([]byte, error) {
	m.mu.RLock()
	e, ok := m.entries[key]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	if !e.expiresAt.IsZero() && !time.Now().Before(e.expiresAt) {
		m.mu.Lock()
		delete(m.entries, key)
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	return append([]byte(nil), e.data...), nil
}

func (m *memoryBackend) delete(key string) error {
	m.mu.Lock()
	delete(m.entries, key)
	m.mu.Unlock()
	return nil
}

func (m *memoryBackend) list(prefix string) (map[string][]byte, error) {
	now := time.Now()
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string][]byte)
	for k, e := range m.entries {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		if !e.expiresAt.IsZero() && !now.Before(e.expiresAt) {
			continue
		}
		out[k] = append([]byte(nil), e.data...)
	}
	return out, nil
}

func (m *memoryBackend) iterate(prefix string, fn func(val []byte) error) error {
	items, err := m.list(prefix)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(items))
	for k := range items {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := fn(items[k]); err != nil {
			if err == ErrStopIteration {
				return nil
			}
			return err
		}
	}
	return nil
}

func (m *memoryBackend) runGC(_ time.Duration, _ float64, stop <-chan struct{}) {
	<-stop
}
