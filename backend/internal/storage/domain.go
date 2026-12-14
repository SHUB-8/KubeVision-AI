package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/kubevision/backend/models"
)

const (
	uiSettingsKey     = "config:ui_settings"
	k8sEventPrefix    = "event:k8s:"
	baselineKeyPrefix = "baseline:"
	incidentKeyPrefix = "incident:stat:"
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

func (s *Store) UpsertK8sEvent(event models.KubernetesEvent) error {
	key := fmt.Sprintf("%s%s:%s", k8sEventPrefix, event.Namespace, event.UID)
	return s.SetWithTTL(key, event, DefaultRetentionTTL)
}

func (s *Store) ListK8sEvents(namespace string, limit int) ([]models.KubernetesEvent, error) {
	events := []models.KubernetesEvent{}
	err := s.IterateValues(k8sEventPrefix+namespace+":", func(val []byte) error {
		var event models.KubernetesEvent
		if err := json.Unmarshal(val, &event); err != nil {
			return nil
		}
		if event.Namespace == namespace {
			events = append(events, event)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(events, func(i, j int) bool {
		left, leftErr := time.Parse(time.RFC3339Nano, events[i].LastObservedAt)
		right, rightErr := time.Parse(time.RFC3339Nano, events[j].LastObservedAt)
		if leftErr != nil || rightErr != nil {
			return events[i].LastObservedAt > events[j].LastObservedAt
		}
		return left.After(right)
	})
	if limit > 0 && len(events) > limit {
		events = events[:limit]
	}
	return events, nil
}

func (s *Store) ListRecentK8sEvents(namespace string, since time.Time) ([]models.KubernetesEvent, error) {
	var events []models.KubernetesEvent
	err := s.IterateValues(k8sEventPrefix+namespace+":", func(val []byte) error {
		var ev models.KubernetesEvent
		if err := json.Unmarshal(val, &ev); err != nil || ev.Namespace != namespace {
			return nil
		}
		observed, err := time.Parse(time.RFC3339Nano, ev.LastObservedAt)
		if err != nil || observed.Before(since) {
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

func (s *Store) SaveBaseline(bl models.Baseline) error {
	if bl.Endpoint == "" {
		bl.Endpoint = "/"
	}
	return s.SetWithTTL(baselineKey(bl.Namespace, bl.Service, bl.Endpoint, bl.Metric, bl.Window), bl, DefaultRetentionTTL)
}

func (s *Store) GetBaselineValue(namespace, service, metric, window string) (float64, error) {
	var bl models.Baseline
	if err := s.Get(baselineKey(namespace, service, "/", metric, window), &bl); err != nil {
		return 0, err
	}
	return bl.Value, nil
}

func (s *Store) ListBaselines(namespace, service, window string) ([]models.Baseline, error) {
	prefix := fmt.Sprintf("%s%s:%s:", baselineKeyPrefix, namespace, service)
	if namespace == "" {
		prefix = baselineKeyPrefix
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
		if bl.Service != service {
			continue
		}
		if window != "" && bl.Window != window {
			continue
		}
		baselines = append(baselines, bl)
	}
	sort.SliceStable(baselines, func(i, j int) bool {
		if baselines[i].Endpoint != baselines[j].Endpoint {
			if baselines[i].Endpoint == "/" {
				return true
			}
			if baselines[j].Endpoint == "/" {
				return false
			}
			return baselines[i].Endpoint < baselines[j].Endpoint
		}
		return baselines[i].Metric < baselines[j].Metric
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
	return s.SetWithTTL(incidentStorageKey(inc.Namespace, inc.Service, inc.Rule), inc, DefaultRetentionTTL)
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
