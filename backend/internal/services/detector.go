package services

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/kubevision/backend/internal/clients/k8s"
	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/internal/storage"
	"github.com/kubevision/backend/models"
)

const (
	eventLookbackWindow = 10 * time.Minute
	probeLookbackWindow = 3 * time.Minute
	probeRecoveryGrace  = 90 * time.Second
)

type Detector struct {
	store      *storage.Store
	k8sClient  k8s.Inventory
	promClient prometheus.MetricsReader
	now        func() time.Time
}

func NewDetector(store *storage.Store, k8sClient k8s.Inventory, promClient prometheus.MetricsReader) *Detector {
	if isNilValue(k8sClient) {
		k8sClient = nil
	}
	if isNilValue(promClient) {
		promClient = nil
	}
	return &Detector{
		store:      store,
		k8sClient:  k8sClient,
		promClient: promClient,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// ScanNamespace evaluates deterministic statistical signatures (RED threshold
// breaches, pod crash/OOM states, resource saturation, PVC issues, and recent
// Kubernetes Warning events) for a namespace and reconciles Incidents in storage.
func (d *Detector) ScanNamespace(ctx context.Context, namespace, window string, thresholds models.ThresholdSettings) ([]models.Incident, error) {
	if d.store == nil || namespace == "" {
		return []models.Incident{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if window == "" {
		window = models.DefaultWindow
	}
	thresholds = sanitizeThresholds(thresholds)

	now := d.now().UTC()
	nowStr := now.Format(time.RFC3339)

	detected := make(map[string]models.Incident)
	putSignal := func(inc models.Incident) {
		inc.Namespace = namespace
		inc.Detector = "statistical"
		inc.ID = storage.IncidentID(namespace, inc.Service, inc.Rule)
		if existing, ok := detected[inc.ID]; ok {
			if severityRank(inc.Severity) > severityRank(existing.Severity) ||
				(severityRank(inc.Severity) == severityRank(existing.Severity) && inc.Value > existing.Value) {
				detected[inc.ID] = inc
			}
			return
		}
		detected[inc.ID] = inc
	}

	var (
		podToWorkload = make(map[string]string)
		podReady      = make(map[string]bool)
		knownServices = prometheus.BuildServiceLookup()
		k8sPodOK      bool
		k8sPVCOK      bool
	)

	if d.k8sClient != nil {
		if pods, err := d.k8sClient.GetPods(ctx, namespace); err == nil {
			k8sPodOK = true
			for _, pod := range pods {
				svc := k8s.PodWorkloadName(pod)
				if svc == "" {
					svc = pod.Name
				}
				podToWorkload[pod.Name] = svc
				podReady[pod.Name] = pod.Ready
				prometheus.RegisterServiceLookupNames(knownServices, svc)
				d.evaluatePodSignatures(pod, svc, putSignal)
			}
		}
		if svcProtocols, err := d.k8sClient.GetServicePortProtocols(ctx, namespace); err == nil {
			for svcName := range svcProtocols {
				prometheus.RegisterServiceLookupNames(knownServices, svcName)
			}
		}
		if pvcs, err := d.k8sClient.GetPersistentVolumeClaims(ctx, namespace); err == nil {
			k8sPVCOK = true
			for _, pvc := range pvcs {
				d.evaluatePVCSignature(pvc, putSignal)
			}
		}
	}

	d.evaluateWarningEvents(namespace, now, podToWorkload, podReady, detected, putSignal)

	var promRedOK, promResOK bool
	if d.promClient != nil {
		promRedOK, promResOK = d.evaluatePrometheusSignatures(ctx, namespace, window, thresholds, podToWorkload, knownServices, putSignal)
	}

	existing, err := d.store.LoadNamespaceIncidents(namespace)
	if err != nil {
		return nil, fmt.Errorf("list existing incidents: %w", err)
	}

	out := make([]models.Incident, 0, len(detected)+len(existing))
	for id, sig := range detected {
		if prev, ok := existing[id]; ok {
			if prev.Status == "resolved" {
				sig.Status = "active"
				sig.FirstSeenAt = nowStr
				sig.Occurrences = 1
			} else {
				sig.Status = prev.Status
				sig.FirstSeenAt = prev.FirstSeenAt
				if sig.FirstSeenAt == "" {
					sig.FirstSeenAt = nowStr
				}
				sig.AcknowledgedAt = prev.AcknowledgedAt
				if sig.LastSeenAt != "" && sig.LastSeenAt == prev.LastSeenAt {
					sig.Occurrences = prev.Occurrences
				} else {
					sig.Occurrences = prev.Occurrences + 1
				}
			}
			if sig.LastSeenAt == "" {
				sig.LastSeenAt = nowStr
			}
			sig.ResolvedAt = ""
		} else {
			sig.Status = "active"
			sig.FirstSeenAt = nowStr
			if sig.LastSeenAt == "" {
				sig.LastSeenAt = nowStr
			}
			sig.Occurrences = 1
		}
		if err := d.store.SaveIncident(sig); err != nil {
			return nil, fmt.Errorf("persist incident %s: %w", id, err)
		}
		out = append(out, sig)
	}

	for id, prev := range existing {
		if _, stillActive := detected[id]; stillActive {
			continue
		}
		if prev.Status != "resolved" && canAutoResolve(prev, k8sPodOK, k8sPVCOK, promRedOK, promResOK) {
			prev.Status = "resolved"
			prev.ResolvedAt = nowStr
			if err := d.store.SaveIncident(prev); err != nil {
				return nil, fmt.Errorf("resolve incident %s: %w", id, err)
			}
		}
		out = append(out, prev)
	}

	sortIncidents(out)
	return out, nil
}

func (d *Detector) GetBaselineValue(namespace, service, metric, window string) (float64, error) {
	if d.store == nil {
		return 0, nil
	}
	return d.store.GetBaselineValue(namespace, service, metric, window)
}

func (d *Detector) ListIncidents(namespace, status, severity string, limit int) ([]models.Incident, error) {
	if d.store == nil {
		return []models.Incident{}, nil
	}
	incidents, err := d.store.ListIncidents(namespace, status, severity)
	if err != nil {
		return nil, err
	}
	sortIncidents(incidents)
	if limit > 0 && len(incidents) > limit {
		incidents = incidents[:limit]
	}
	return incidents, nil
}

func (d *Detector) UpdateIncidentStatus(id, nextStatus string) (*models.Incident, error) {
	if d.store == nil {
		return nil, fmt.Errorf("storage not initialized")
	}
	inc, err := d.store.GetIncident(id)
	if err != nil {
		return nil, err
	}
	nowStr := d.now().UTC().Format(time.RFC3339)
	switch nextStatus {
	case "acknowledged":
		if inc.Status == "resolved" {
			return &inc, nil
		}
		inc.Status = "acknowledged"
		if inc.AcknowledgedAt == "" {
			inc.AcknowledgedAt = nowStr
		}
	case "resolved":
		inc.Status = "resolved"
		inc.ResolvedAt = nowStr
	default:
		return nil, fmt.Errorf("unsupported incident status %q", nextStatus)
	}
	if err := d.store.SaveIncident(inc); err != nil {
		return nil, err
	}
	return &inc, nil
}

func canAutoResolve(inc models.Incident, k8sPodOK, k8sPVCOK, promRedOK, promResOK bool) bool {
	if inc.Evidence.Source == "k8s-event" {
		return true
	}
	switch inc.Category {
	case "red":
		return promRedOK
	case "resource":
		return promResOK
	case "pod":
		return k8sPodOK
	case "storage":
		return k8sPVCOK
	default:
		return false
	}
}

func podServiceName(pod string, podToWorkload map[string]string) string {
	if svc, ok := podToWorkload[pod]; ok && svc != "" {
		return svc
	}
	return k8s.ExtractServiceName(pod)
}

func sanitizeThresholds(t models.ThresholdSettings) models.ThresholdSettings {
	if t.ErrorRateWarning <= 0 {
		t.ErrorRateWarning = 0.01
	}
	if t.ErrorRateCritical <= t.ErrorRateWarning {
		t.ErrorRateCritical = math.Max(0.05, t.ErrorRateWarning)
	}
	if t.LatencyWarning <= 0 {
		t.LatencyWarning = 0.5
	}
	if t.LatencyCritical <= t.LatencyWarning {
		t.LatencyCritical = math.Max(1.0, t.LatencyWarning)
	}
	if t.CPUWarning <= 0 {
		t.CPUWarning = 0.7
	}
	if t.CPUCritical <= t.CPUWarning {
		t.CPUCritical = math.Max(0.9, t.CPUWarning)
	}
	if t.MemoryWarning <= 0 {
		t.MemoryWarning = 0.7
	}
	if t.MemoryCritical <= t.MemoryWarning {
		t.MemoryCritical = math.Max(0.9, t.MemoryWarning)
	}
	return t
}

func severityRank(s string) int {
	switch s {
	case "critical":
		return 2
	case "warning":
		return 1
	default:
		return 0
	}
}

func statusRank(s string) int {
	switch s {
	case "active":
		return 3
	case "acknowledged":
		return 2
	case "resolved":
		return 1
	default:
		return 0
	}
}

func sortIncidents(incidents []models.Incident) {
	sort.SliceStable(incidents, func(i, j int) bool {
		if si, sj := statusRank(incidents[i].Status), statusRank(incidents[j].Status); si != sj {
			return si > sj
		}
		if incidents[i].Status != "resolved" {
			if vi, vj := severityRank(incidents[i].Severity), severityRank(incidents[j].Severity); vi != vj {
				return vi > vj
			}
		}
		ti, errI := time.Parse(time.RFC3339, incidents[i].LastSeenAt)
		tj, errJ := time.Parse(time.RFC3339, incidents[j].LastSeenAt)
		if errI == nil && errJ == nil && !ti.Equal(tj) {
			return ti.After(tj)
		}
		if incidents[i].LastSeenAt != incidents[j].LastSeenAt {
			return incidents[i].LastSeenAt > incidents[j].LastSeenAt
		}
		return incidents[i].ID < incidents[j].ID
	})
}

func nonEmptyOr(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}
