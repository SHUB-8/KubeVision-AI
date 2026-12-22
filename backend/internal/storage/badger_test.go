package storage

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kubevision/backend/models"
)

func TestStoreIterateValues(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(filepath.Join(dir, "badger"))
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer store.Close()

	payload1 := map[string]string{"name": "event-1"}
	payload2 := map[string]string{"name": "event-2"}
	payload3 := map[string]string{"name": "other-1"}

	if err := store.Set("event:k8s:test:1", payload1); err != nil {
		t.Fatalf("set failed: %v", err)
	}
	if err := store.Set("event:k8s:test:2", payload2); err != nil {
		t.Fatalf("set failed: %v", err)
	}
	if err := store.Set("other:k8s:test:3", payload3); err != nil {
		t.Fatalf("set failed: %v", err)
	}

	var count int
	err = store.IterateValues("event:k8s:test:", func(val []byte) error {
		var item map[string]string
		if err := json.Unmarshal(val, &item); err != nil {
			return err
		}
		count++
		return nil
	})
	if err != nil {
		t.Fatalf("IterateValues failed: %v", err)
	}
	if count != 2 {
		t.Errorf("expected 2 items, got %d", count)
	}

	// Test early stop
	var earlyCount int
	err = store.IterateValues("event:k8s:test:", func(val []byte) error {
		earlyCount++
		return ErrStopIteration
	})
	if err != nil {
		t.Fatalf("IterateValues early stop failed: %v", err)
	}
	if earlyCount != 1 {
		t.Errorf("expected early stop at 1 item, got %d", earlyCount)
	}
}

func init() {
	_ = os.Setenv("TMPDIR", "/tmp")
}

func TestMemoryStoreDomainOperations(t *testing.T) {
	store := NewMemoryStore()
	defer store.Close()

	// UI settings
	if _, ok, err := store.GetUISettings(); err != nil || ok {
		t.Fatalf("expected empty settings, got ok=%v err=%v", ok, err)
	}
	if err := store.SaveUISettings(models.UISettings{Namespace: "boutique", TimeWindow: "15m"}); err != nil {
		t.Fatal(err)
	}
	if cfg, ok, err := store.GetUISettings(); err != nil || !ok || cfg.Namespace != "boutique" {
		t.Fatalf("unexpected settings: cfg=%+v ok=%v err=%v", cfg, ok, err)
	}

	// Events ordering
	now := time.Now().UTC().Truncate(time.Second)
	_ = store.UpsertK8sEvent(models.KubernetesEvent{UID: "old", Namespace: "boutique", LastObservedAt: now.Add(-10 * time.Minute).Format(time.RFC3339Nano)})
	_ = store.UpsertK8sEvent(models.KubernetesEvent{UID: "mid", Namespace: "boutique", LastObservedAt: now.Add(-5 * time.Minute).Format(time.RFC3339Nano)})
	_ = store.UpsertK8sEvent(models.KubernetesEvent{UID: "new", Namespace: "boutique", LastObservedAt: now.Add(-1 * time.Minute).Format(time.RFC3339Nano)})
	events, err := store.ListK8sEvents("boutique", 1)
	if err != nil || len(events) != 1 || events[0].UID != "new" {
		t.Fatalf("expected newest event first, got %+v err=%v", events, err)
	}
	ranged, err := store.ListK8sEventsInRange("boutique", 1, now.Add(-12*time.Minute).Unix(), now.Add(-4*time.Minute).Unix())
	if err != nil || len(ranged) != 1 || ranged[0].UID != "mid" {
		t.Fatalf("expected in-range event mid despite newer out-of-range event, got %+v err=%v", ranged, err)
	}

	// Incident NotFound sentinel
	if _, err := store.GetIncident("boutique:missing:error_rate"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}
