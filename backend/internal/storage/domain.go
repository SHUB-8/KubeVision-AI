package storage

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/kubevision/backend/models"
)

const (
	uiSettingsKey       = "config:ui_settings"
	k8sEventPrefix      = "event:k8s:"
	k8sEventIndexPrefix = "event:k8s_idx:"
	baselineKeyPrefix   = "baseline:"
	incidentKeyPrefix   = "incident:stat:"
)

func (s *Store) GetUISettings() (models.UISettings, bool, error) {
	var settings models.UISettings
	err := s.Get(uiSettingsKey, &settings)
	if errors.Is(err, ErrNotFound) {
		return models.UISettings{}, false, nil
	}
	if err != nil {
		return models.UISettings{}, false, err
	}
	return settings, true, nil
}

func (s *Store) SaveUISettings(settings models.UISettings) error {
	return s.Set(uiSettingsKey, settings)
}

func k8sEventTimestampNano(ts string) int64 {
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		return t.UTC().UnixNano()
	}
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return t.UTC().UnixNano()
	}
	return 0
}

func k8sEventIndexKey(namespace string, tsNano int64, uid string) string {
	// Inverted timestamp orders newest events first during forward prefix iteration.
	inv := math.MaxInt64 - max(0, tsNano)
	return fmt.Sprintf("%s%s:%020d:%s", k8sEventIndexPrefix, namespace, inv, uid)
}

func (s *Store) UpsertK8sEvent(event models.KubernetesEvent) error {
	key := fmt.Sprintf("%s%s:%s", k8sEventPrefix, event.Namespace, event.UID)
	idxKey := k8sEventIndexKey(event.Namespace, k8sEventTimestampNano(event.LastObservedAt), event.UID)
	data, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("failed to marshal event: %w", err)
	}
	return s.backend.setBatch([]batchEntry{
		{key: key, val: data, ttl: DefaultRetentionTTL},
		{key: idxKey, val: data, ttl: DefaultRetentionTTL},
	})
}

func (s *Store) ListK8sEvents(namespace string, limit int) ([]models.KubernetesEvent, error) {
	return s.ListK8sEventsInRange(namespace, limit, 0, 0)
}

func (s *Store) ListK8sEventsInRange(namespace string, limit int, startSec, endSec int64) ([]models.KubernetesEvent, error) {
	hasRange := startSec > 0 && endSec > startSec
	var startNano, endNano int64
	if hasRange {
		startNano = time.Unix(startSec, 0).UTC().UnixNano()
		// Include fractional seconds within endSec to match second-level ts.Unix() <= endSec bounds.
		endNano = time.Unix(endSec+1, 0).UTC().UnixNano() - 1
	}

	events := []models.KubernetesEvent{}
	seenUID := make(map[string]struct{})
	indexedFound := false
	err := s.IterateValues(k8sEventIndexPrefix+namespace+":", func(val []byte) error {
		indexedFound = true
		var event models.KubernetesEvent
		if err := json.Unmarshal(val, &event); err != nil || event.Namespace != namespace {
			return nil
		}
		if _, dup := seenUID[event.UID]; dup {
			return nil
		}
		seenUID[event.UID] = struct{}{}
		if hasRange {
			obsNano := k8sEventTimestampNano(event.LastObservedAt)
			if obsNano == 0 {
				return nil
			}
			if obsNano < startNano {
				return ErrStopIteration
			}
			if obsNano > endNano {
				return nil
			}
		}
		events = append(events, event)
		if limit > 0 && len(events) >= limit {
			return ErrStopIteration
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if indexedFound {
		return events, nil
	}

	// Fallback for legacy/unindexed records stored directly under k8sEventPrefix.
	err = s.IterateValues(k8sEventPrefix+namespace+":", func(val []byte) error {
		var event models.KubernetesEvent
		if err := json.Unmarshal(val, &event); err != nil {
			return nil
		}
		if event.Namespace != namespace {
			return nil
		}
		if hasRange {
			obsNano := k8sEventTimestampNano(event.LastObservedAt)
			if obsNano == 0 || obsNano < startNano || obsNano > endNano {
				return nil
			}
		}
		events = append(events, event)
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(events, func(a, b models.KubernetesEvent) int {
		return cmp.Compare(k8sEventTimestampNano(b.LastObservedAt), k8sEventTimestampNano(a.LastObservedAt))
	})
	if limit > 0 && len(events) > limit {
		events = events[:limit]
	}
	return events, nil
}

func (s *Store) ListRecentK8sEvents(namespace string, since time.Time) ([]models.KubernetesEvent, error) {
	sinceNano := since.UTC().UnixNano()
	var events []models.KubernetesEvent
	seenUID := make(map[string]struct{})
	indexedFound := false
	err := s.IterateValues(k8sEventIndexPrefix+namespace+":", func(val []byte) error {
		indexedFound = true
		var ev models.KubernetesEvent
		if err := json.Unmarshal(val, &ev); err != nil || ev.Namespace != namespace {
			return nil
		}
		obsNano := k8sEventTimestampNano(ev.LastObservedAt)
		if obsNano < sinceNano {
			return ErrStopIteration
		}
		if _, dup := seenUID[ev.UID]; dup {
			return nil
		}
		seenUID[ev.UID] = struct{}{}
		events = append(events, ev)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if indexedFound {
		return events, nil
	}

	err = s.IterateValues(k8sEventPrefix+namespace+":", func(val []byte) error {
		var ev models.KubernetesEvent
		if err := json.Unmarshal(val, &ev); err != nil || ev.Namespace != namespace {
			return nil
		}
		if k8sEventTimestampNano(ev.LastObservedAt) < sinceNano {
			return nil
		}
		events = append(events, ev)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

func baselineKey(namespace, service, endpoint, metric, window string) string {
	if endpoint == "" || endpoint == "/" {
		return fmt.Sprintf("%s%s:%s:%s:%s", baselineKeyPrefix, namespace, service, metric, window)
	}
	return fmt.Sprintf("%s%s:%s:ep:%s:%s:%s", baselineKeyPrefix, namespace, service, endpoint, metric, window)
}

func (s *Store) SaveBaselinesBatch(baselines []models.Baseline) error {
	if len(baselines) == 0 {
		return nil
	}
	items := make([]batchEntry, 0, len(baselines))
	for _, bl := range baselines {
		if bl.Endpoint == "" {
			bl.Endpoint = "/"
		}
		data, err := json.Marshal(bl)
		if err != nil {
			return fmt.Errorf("failed to marshal baseline: %w", err)
		}
		items = append(items, batchEntry{
			key: baselineKey(bl.Namespace, bl.Service, bl.Endpoint, bl.Metric, bl.Window),
			val: data,
			ttl: DefaultRetentionTTL,
		})
	}
	return s.backend.setBatch(items)
}

func (s *Store) GetBaselineValue(namespace, service, metric, window string) (float64, error) {
	var bl models.Baseline
	if err := s.Get(baselineKey(namespace, service, "/", metric, window), &bl); err != nil {
		return 0, err
	}
	return bl.Value, nil
}

func (s *Store) ListBaselines(namespace, service, window string) ([]models.Baseline, error) {
	var prefix string
	switch {
	case namespace == "":
		prefix = baselineKeyPrefix
	case service == "":
		prefix = baselineKeyPrefix + namespace + ":"
	default:
		prefix = fmt.Sprintf("%s%s:%s:", baselineKeyPrefix, namespace, service)
	}
	data, err := s.List(prefix)
	if err != nil {
		return nil, err
	}
	baselines := []models.Baseline{}
	for _, raw := range data {
		var bl models.Baseline
		if err := json.Unmarshal(raw, &bl); err != nil {
			continue
		}
		if namespace != "" && bl.Namespace != namespace {
			continue
		}
		if service != "" && bl.Service != service {
			continue
		}
		if window != "" && bl.Window != window {
			continue
		}
		baselines = append(baselines, bl)
	}
	slices.SortStableFunc(baselines, func(a, b models.Baseline) int {
		if a.Endpoint != b.Endpoint {
			if a.Endpoint == "/" {
				return -1
			}
			if b.Endpoint == "/" {
				return 1
			}
			return cmp.Compare(a.Endpoint, b.Endpoint)
		}
		return cmp.Compare(a.Metric, b.Metric)
	})
	return baselines, nil
}

func IncidentID(namespace, service, rule string) string {
	return namespace + ":" + service + ":" + rule
}

func ParseIncidentID(id string) (namespace, service, rule string, ok bool) {
	parts := strings.SplitN(id, ":", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

func incidentStorageKey(namespace, service, rule string) string {
	return incidentKeyPrefix + namespace + ":" + service + ":" + rule
}

func (s *Store) SaveIncident(inc models.Incident) error {
	if inc.ID == "" {
		inc.ID = IncidentID(inc.Namespace, inc.Service, inc.Rule)
	}
	// Active and acknowledged incidents remain persisted until resolved so an
	// operator acknowledgement or ongoing issue is never silently expired.
	ttl := time.Duration(0)
	if inc.Status == "resolved" {
		ttl = DefaultRetentionTTL
	}
	return s.SetWithTTL(incidentStorageKey(inc.Namespace, inc.Service, inc.Rule), inc, ttl)
}

func (s *Store) SaveIncidentsBatch(incidents []models.Incident) error {
	if len(incidents) == 0 {
		return nil
	}
	items := make([]batchEntry, 0, len(incidents))
	for _, inc := range incidents {
		if inc.ID == "" {
			inc.ID = IncidentID(inc.Namespace, inc.Service, inc.Rule)
		}
		ttl := time.Duration(0)
		if inc.Status == "resolved" {
			ttl = DefaultRetentionTTL
		}
		data, err := json.Marshal(inc)
		if err != nil {
			return fmt.Errorf("failed to marshal incident: %w", err)
		}
		items = append(items, batchEntry{
			key: incidentStorageKey(inc.Namespace, inc.Service, inc.Rule),
			val: data,
			ttl: ttl,
		})
	}
	return s.backend.setBatch(items)
}

func (s *Store) GetIncident(id string) (models.Incident, error) {
	ns, svc, rule, ok := ParseIncidentID(id)
	if !ok {
		return models.Incident{}, fmt.Errorf("invalid incident id %q", id)
	}
	var inc models.Incident
	if err := s.Get(incidentStorageKey(ns, svc, rule), &inc); err != nil {
		return models.Incident{}, err
	}
	return inc, nil
}

func (s *Store) LoadNamespaceIncidents(namespace string) (map[string]models.Incident, error) {
	raw, err := s.List(incidentKeyPrefix + namespace + ":")
	if err != nil {
		return nil, err
	}
	out := make(map[string]models.Incident, len(raw))
	for _, b := range raw {
		var inc models.Incident
		if json.Unmarshal(b, &inc) == nil && inc.ID != "" {
			out[inc.ID] = inc
		}
	}
	return out, nil
}

func (s *Store) ListIncidents(namespace, status, severity string) ([]models.Incident, error) {
	prefix := incidentKeyPrefix
	if namespace != "" {
		prefix = incidentKeyPrefix + namespace + ":"
	}
	raw, err := s.List(prefix)
	if err != nil {
		return nil, err
	}
	incidents := make([]models.Incident, 0, len(raw))
	for _, b := range raw {
		var inc models.Incident
		if err := json.Unmarshal(b, &inc); err != nil {
			continue
		}
		if namespace != "" && inc.Namespace != namespace {
			continue
		}
		if status != "" && inc.Status != status {
			continue
		}
		if severity != "" && inc.Severity != severity {
			continue
		}
		incidents = append(incidents, inc)
	}
	return incidents, nil
}
