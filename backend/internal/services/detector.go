package services

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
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

		pods         []models.PodInfo
		podsErr      error
		svcProtocols map[string]string
		svcProtoErr  error
		pvcs         []models.PVCInfo
		pvcsErr      error
		existing     map[string]models.Incident
		existingErr  error
		podRes       prometheus.PodResources
	)

	var wave1 sync.WaitGroup
	if d.k8sClient != nil {
		wave1.Add(3)
		go func() {
			defer wave1.Done()
			pods, podsErr = d.k8sClient.GetPods(ctx, namespace)
		}()
		go func() {
			defer wave1.Done()
			svcProtocols, svcProtoErr = d.k8sClient.GetServicePortProtocols(ctx, namespace)
		}()
		go func() {
			defer wave1.Done()
			pvcs, pvcsErr = d.k8sClient.GetPersistentVolumeClaims(ctx, namespace)
		}()
	}
	wave1.Add(1)
	go func() {
		defer wave1.Done()
		existing, existingErr = d.store.LoadNamespaceIncidents(namespace)
	}()
	if d.promClient != nil {
		wave1.Add(1)
		go func() {
			defer wave1.Done()
			podRes, _ = d.promClient.FetchPodResources(ctx, namespace)
		}()
	}
	wave1.Wait()

	if existingErr != nil {
		return nil, fmt.Errorf("list existing incidents: %w", existingErr)
	}

	if d.k8sClient != nil {
		if podsErr == nil {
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
		if svcProtoErr == nil {
			for svcName := range svcProtocols {
				prometheus.RegisterServiceLookupNames(knownServices, svcName)
			}
		}
		if pvcsErr == nil {
			k8sPVCOK = true
			for _, pvc := range pvcs {
				d.evaluatePVCSignature(pvc, putSignal)
			}
		}
	}

	d.evaluateWarningEvents(namespace, now, podToWorkload, podReady, detected, putSignal)

	var promRedErrorsOK, promRedLatencyOK, promResOK bool
	if d.promClient != nil {
		promRedErrorsOK, promRedLatencyOK, promResOK = d.evaluatePrometheusSignaturesWithPodResources(
			ctx, namespace, window, thresholds, podToWorkload, knownServices, podRes, putSignal,
		)
	}

	out := make([]models.Incident, 0, len(detected)+len(existing))
	toSave := make([]models.Incident, 0, len(detected)+len(existing))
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
		toSave = append(toSave, sig)
		out = append(out, sig)
	}

	for _, prev := range existing {
		if _, stillActive := detected[prev.ID]; stillActive {
			continue
		}
		if prev.Status != "resolved" && d.canAutoResolve(prev, k8sPodOK, k8sPVCOK, promRedErrorsOK, promRedLatencyOK, promResOK) {
			prev.Status = "resolved"
			prev.ResolvedAt = nowStr
			toSave = append(toSave, prev)
		}
		out = append(out, prev)
	}

	if err := d.store.SaveIncidentsBatch(toSave); err != nil {
		return nil, fmt.Errorf("persist incidents batch: %w", err)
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

func (d *Detector) canAutoResolve(inc models.Incident, k8sPodOK, k8sPVCOK, promRedErrorsOK, promRedLatencyOK, promResOK bool) bool {
	if inc.Evidence.Source == "k8s-event" {
		// Only auto-resolve K8s event incidents when the K8s API is healthy (or unconfigured in unit tests).
		return d.k8sClient == nil || k8sPodOK
	}
	switch inc.Category {
	case "red":
		switch inc.Rule {
		case "error_rate", "error_regression":
			return promRedErrorsOK
		case "latency_p95", "latency_regression":
			return promRedLatencyOK
		default:
			return promRedErrorsOK && promRedLatencyOK
		}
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
