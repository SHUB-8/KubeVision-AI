package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/dgraph-io/badger/v4"
)

const DefaultRetentionTTL = 7 * 24 * time.Hour

var (
	ErrStopIteration = errors.New("stop iteration")
	ErrNotFound      = errors.New("key not found")
)

type batchEntry struct {
	key string
	val []byte
	ttl time.Duration
}

type kvBackend interface {
	close() error
	set(key string, val []byte, ttl time.Duration) error
	setBatch(items []batchEntry) error
	get(key string) ([]byte, error)
	delete(key string) error
	list(prefix string) (map[string][]byte, error)
	iterate(prefix string, fn func(val []byte) error) error
	runGC(interval time.Duration, discardRatio float64, stop <-chan struct{})
}

type Store struct {
	backend kvBackend
}

func NewStore(path string) (*Store, error) {
	opts := badger.DefaultOptions(path).
		WithNumVersionsToKeep(1).
		WithLogger(nil)

	db, err := badger.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("failed to open badger: %w", err)
	}
	return &Store{backend: &badgerBackend{db: db}}, nil
}

func (s *Store) Close() error {
	return s.backend.close()
}

func (s *Store) Set(key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("failed to marshal value: %w", err)
	}
	return s.backend.set(key, data, 0)
}

func (s *Store) SetWithTTL(key string, value any, ttl time.Duration) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("failed to marshal value: %w", err)
	}
	return s.backend.set(key, data, ttl)
}

// RunValueLogGC periodically reclaims obsolete value-log data. Badger returns
// ErrNoRewrite when no file currently meets the discard threshold; that is a
// normal idle result, not a GC failure.
func (s *Store) RunValueLogGC(interval time.Duration, discardRatio float64, stop <-chan struct{}) {
	s.backend.runGC(interval, discardRatio, stop)
}

func (s *Store) Get(key string, dest any) error {
	raw, err := s.backend.get(key)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dest)
}

func (s *Store) Delete(key string) error {
	return s.backend.delete(key)
}

func (s *Store) List(prefix string) (map[string][]byte, error) {
	return s.backend.list(prefix)
}

// IterateValues iterates over items matching prefix, passing each item's value to fn.
// If fn returns an error or ErrStopIteration, iteration stops early.
func (s *Store) IterateValues(prefix string, fn func(val []byte) error) error {
	return s.backend.iterate(prefix, fn)
}

type badgerBackend struct {
	db *badger.DB
}

func (b *badgerBackend) close() error {
	return b.db.Close()
}

func (b *badgerBackend) set(key string, val []byte, ttl time.Duration) error {
	return b.db.Update(func(txn *badger.Txn) error {
		entry := badger.NewEntry([]byte(key), val)
		if ttl > 0 {
			entry = entry.WithTTL(ttl)
		}
		return txn.SetEntry(entry)
	})
}

func (b *badgerBackend) setBatch(items []batchEntry) error {
	if len(items) == 0 {
		return nil
	}
	wb := b.db.NewWriteBatch()
	defer wb.Cancel()
	for _, it := range items {
		entry := badger.NewEntry([]byte(it.key), it.val)
		if it.ttl > 0 {
			entry = entry.WithTTL(it.ttl)
		}
		if err := wb.SetEntry(entry); err != nil {
			return err
		}
	}
	return wb.Flush()
}

func (b *badgerBackend) get(key string) ([]byte, error) {
	var out []byte
	err := b.db.View(func(txn *badger.Txn) error {
		item, err := txn.Get([]byte(key))
		if errors.Is(err, badger.ErrKeyNotFound) {
			return fmt.Errorf("%w: %s", ErrNotFound, key)
		}
		if err != nil {
			return err
		}
		return item.Value(func(val []byte) error {
			out = append([]byte(nil), val...)
			return nil
		})
	})
	return out, err
}

func (b *badgerBackend) delete(key string) error {
	return b.db.Update(func(txn *badger.Txn) error {
		return txn.Delete([]byte(key))
	})
}

func (b *badgerBackend) list(prefix string) (map[string][]byte, error) {
	result := make(map[string][]byte)
	prefixBytes := []byte(prefix)
	return result, b.db.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.Prefix = prefixBytes
		it := txn.NewIterator(opts)
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			item := it.Item()
			key := string(item.Key())
			err := item.Value(func(val []byte) error {
				result[key] = append([]byte{}, val...)
				return nil
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (b *badgerBackend) iterate(prefix string, fn func(val []byte) error) error {
	prefixBytes := []byte(prefix)
	return b.db.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.Prefix = prefixBytes
		it := txn.NewIterator(opts)
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			err := it.Item().Value(fn)
			if err != nil {
				if errors.Is(err, ErrStopIteration) {
					return nil
				}
				return err
			}
		}
		return nil
	})
}

func (b *badgerBackend) runGC(interval time.Duration, discardRatio float64, stop <-chan struct{}) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	if discardRatio <= 0 || discardRatio >= 1 {
		discardRatio = 0.5
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			for {
				err := b.db.RunValueLogGC(discardRatio)
				if errors.Is(err, badger.ErrNoRewrite) {
					break
				}
				if err != nil {
					slog.Warn("Badger value-log GC failed", "error", err)
					break
				}
			}
		}
	}
}
