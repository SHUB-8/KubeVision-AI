package services

import (
	"context"
	"encoding/json"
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
	incidentKeyPrefix    = "incident:stat:"
	eventLookbackWindow  = 10 * time.Minute
	probeLookbackWindow  = 3 * time.Minute
	probeRecoveryGrace   = 90 * time.Second
	histogramPegBoundary = 10.0
)

type Detector struct {
	store      *storage.Store
	k8sClient  *k8s.Client
	promClient *prometheus.Client
	now        func() time.Time
}

func NewDetector(store *storage.Store, k8sClient *k8s.Client, promClient *prometheus.Client) *Detector {
	return &Detector{
		store:      store,
		k8sClient:  k8sClient,
		promClient: promClient,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

func incidentKey(namespace, service, rule string) string {
	return incidentKeyPrefix + namespace + ":" + service + ":" + rule
}

func incidentID(namespace, service, rule string) string {
	return namespace + ":" + service + ":" + rule
}

// ScanNamespace evaluates deterministic statistical signatures (RED threshold
// breaches, pod crash/OOM states, resource saturation, PVC issues, and recent
// Kubernetes Warning events) for a namespace and reconciles Incidents in BadgerDB.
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
		inc.ID = incidentID(namespace, inc.Service, inc.Rule)
		key := incidentKey(namespace, inc.Service, inc.Rule)
		if existing, ok := detected[key]; ok {
			// Keep higher severity if multiple pods of the same workload triggered.
			if severityRank(inc.Severity) > severityRank(existing.Severity) ||
				(severityRank(inc.Severity) == severityRank(existing.Severity) && inc.Value > existing.Value) {
				detected[key] = inc
			}
			return
		}
		detected[key] = inc
	}

	var (
		podToWorkload = make(map[string]string)
		podReady      = make(map[string]bool)
		knownServices = prometheus.BuildServiceLookup()
		k8sPodOK      bool
		k8sPVCOK      bool
	)

	// 1. Kubernetes pod and PVC signatures
	if d.k8sClient != nil {
		if pods, err := d.k8sClient.GetPods(ctx, namespace); err == nil {
			k8sPodOK = true
			for _, pod := range pods {
				svc := pod.WorkloadName
				if svc == "" {
					svc = k8s.ExtractServiceName(pod.Name)
				}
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

	// 2. Recent Kubernetes Warning events persisted in BadgerDB
	d.evaluateWarningEvents(namespace, now, podToWorkload, podReady, detected, putSignal)

	// 3. Prometheus RED & Pod resource saturation signatures
	var promRedOK, promResOK bool
	if d.promClient != nil {
		promRedOK, promResOK = d.evaluatePrometheusSignatures(ctx, namespace, window, thresholds, podToWorkload, knownServices, putSignal)
	}

	// 4. Reconcile detected signals against persisted Incidents in BadgerDB
	existingRaw, err := d.store.List(incidentKeyPrefix + namespace + ":")
	if err != nil {
		return nil, fmt.Errorf("list existing incidents: %w", err)
	}

	existing := make(map[string]models.Incident, len(existingRaw))
	for k, raw := range existingRaw {
		var inc models.Incident
		if json.Unmarshal(raw, &inc) == nil {
			existing[k] = inc
		}
	}

	out := make([]models.Incident, 0, len(detected)+len(existing))
	for key, sig := range detected {
		if prev, ok := existing[key]; ok {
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
		if err := d.store.SetWithTTL(key, sig, storage.DefaultRetentionTTL); err != nil {
			return nil, fmt.Errorf("persist incident %s: %w", key, err)
		}
		out = append(out, sig)
	}

	// Auto-resolve previously active/acknowledged incidents when their backing check
	// succeeded cleanly and no longer observes the signature.
	for key, prev := range existing {
		if _, stillActive := detected[key]; stillActive {
			continue
		}
		if prev.Status != "resolved" && canAutoResolve(prev, k8sPodOK, k8sPVCOK, promRedOK, promResOK) {
			prev.Status = "resolved"
			prev.ResolvedAt = nowStr
			if err := d.store.SetWithTTL(key, prev, storage.DefaultRetentionTTL); err != nil {
				return nil, fmt.Errorf("resolve incident %s: %w", key, err)
			}
		}
		out = append(out, prev)
	}

	sortIncidents(out)
	return out, nil
}

func (d *Detector) evaluatePodSignatures(pod models.PodInfo, svc string, emit func(models.Incident)) {
	if pod.TerminatedReason == "OOMKilled" {
		emit(models.Incident{
			Service:  svc,
			Rule:     "oom_killed",
			Category: "pod",
			Severity: "critical",
			Title:    fmt.Sprintf("%s OOMKilled", svc),
			Summary:  fmt.Sprintf("Pod %s was terminated due to OOMKilled (%d restarts).", pod.Name, pod.Restart),
			Value:    float64(max(1, int(pod.Restart))),
			Unit:     "count",
			Evidence: models.IncidentEvidence{
				Pod:         pod.Name,
				Source:      "k8s-pod",
				EventReason: "OOMKilled",
				LogKeyword:  "oom|killed|memory",
			},
		})
		return
	}

	switch pod.WaitingReason {
	case "CrashLoopBackOff", "CreateContainerConfigError":
		emit(models.Incident{
			Service:  svc,
			Rule:     "pod_crash",
			Category: "pod",
			Severity: "critical",
			Title:    fmt.Sprintf("%s in %s", svc, pod.WaitingReason),
			Summary:  fmt.Sprintf("Pod %s is failing to start (%s, %d restarts).", pod.Name, pod.WaitingReason, pod.Restart),
			Value:    float64(max(1, int(pod.Restart))),
			Unit:     "count",
			Evidence: models.IncidentEvidence{
				Pod:         pod.Name,
				Source:      "k8s-pod",
				EventReason: pod.WaitingReason,
				LogKeyword:  "error|panic|exception|fatal",
			},
		})
		return
	case "ImagePullBackOff", "ErrImagePull", "InvalidImageName":
		emit(models.Incident{
			Service:  svc,
			Rule:     "pod_crash",
			Category: "pod",
			Severity: "warning",
			Title:    fmt.Sprintf("%s image pull failure (%s)", svc, pod.WaitingReason),
			Summary:  fmt.Sprintf("Pod %s cannot pull its container image (%s).", pod.Name, pod.WaitingReason),
			Value:    1,
			Unit:     "count",
			Evidence: models.IncidentEvidence{
				Pod:         pod.Name,
				Source:      "k8s-pod",
				EventReason: pod.WaitingReason,
			},
		})
		return
	}

	if pod.Status == "Failed" {
		emit(models.Incident{
			Service:  svc,
			Rule:     "pod_crash",
			Category: "pod",
			Severity: "critical",
			Title:    fmt.Sprintf("%s pod failed", svc),
			Summary:  fmt.Sprintf("Pod %s is in Failed phase (reason: %s).", pod.Name, nonEmptyOr(pod.TerminatedReason, "unknown")),
			Value:    1,
			Unit:     "count",
			Evidence: models.IncidentEvidence{
				Pod:        pod.Name,
				Source:     "k8s-pod",
				LogKeyword: "error|fatal|panic",
			},
		})
	} else if pod.Status == "Pending" {
		emit(models.Incident{
			Service:  svc,
			Rule:     "pod_pending",
			Category: "pod",
			Severity: "warning",
			Title:    fmt.Sprintf("%s pod pending", svc),
			Summary:  fmt.Sprintf("Pod %s is stuck in Pending phase.", pod.Name),
			Value:    1,
			Unit:     "count",
			Evidence: models.IncidentEvidence{
				Pod:    pod.Name,
				Source: "k8s-pod",
			},
		})
	}
}

func (d *Detector) evaluatePVCSignature(pvc models.PVCInfo, emit func(models.Incident)) {
	if pvc.Status == "Bound" || pvc.Status == "" {
		return
	}
	severity := "warning"
	if pvc.Status == "Lost" {
		severity = "critical"
	}
	emit(models.Incident{
		Service:  pvc.Name,
		Rule:     "pvc_pending",
		Category: "storage",
		Severity: severity,
		Title:    fmt.Sprintf("PVC %s is %s", pvc.Name, pvc.Status),
		Summary:  fmt.Sprintf("PersistentVolumeClaim %s is in %s state.", pvc.Name, pvc.Status),
		Value:    1,
		Unit:     "count",
		Evidence: models.IncidentEvidence{
			Source:      "k8s-pvc",
			EventReason: pvc.Status,
		},
	})
}

func (d *Detector) evaluateWarningEvents(
	namespace string,
	now time.Time,
	podToWorkload map[string]string,
	podReady map[string]bool,
	alreadyDetected map[string]models.Incident,
	emit func(models.Incident),
) {
	cutoff := now.Add(-eventLookbackWindow)
	probeCutoff := now.Add(-probeLookbackWindow)
	_ = d.store.IterateValues("event:k8s:"+namespace+":", func(val []byte) error {
		var ev models.KubernetesEvent
		if err := json.Unmarshal(val, &ev); err != nil || ev.Namespace != namespace {
			return nil
		}
		observed, err := time.Parse(time.RFC3339Nano, ev.LastObservedAt)
		if err != nil || observed.Before(cutoff) {
			return nil
		}

		svc := ev.InvolvedObjectName
		if mapped, ok := podToWorkload[ev.InvolvedObjectName]; ok && mapped != "" {
			svc = mapped
		} else if ev.InvolvedObjectKind == "Pod" && ev.InvolvedObjectName != "" {
			svc = k8s.ExtractServiceName(ev.InvolvedObjectName)
		}
		if svc == "" {
			return nil
		}

		var rule, category, severity, title string
		switch ev.Reason {
		case "Unhealthy":
			// Startup probes routinely fail 1-2x before a container binds its port.
			// Ignore or auto-resolve once the pod is Ready (or outside the tighter probe window).
			isReady, knownPod := podReady[ev.InvolvedObjectName]
			if observed.Before(probeCutoff) {
				return nil
			}
			if knownPod && isReady {
				if ev.Count < 2 || now.Sub(observed) > probeRecoveryGrace {
					return nil
				}
			}
			rule = "probe_unhealthy"
			category = "pod"
			severity = "warning"
			if ev.Count >= 3 {
				severity = "critical"
			}
			title = fmt.Sprintf("%s health probe failing", svc)
		case "OOMKilling":
			rule = "oom_killed"
			category = "pod"
			severity = "critical"
			title = fmt.Sprintf("%s OOMKilled", svc)
		case "Evicted":
			rule = "pod_evicted"
			category = "pod"
			severity = "critical"
			title = fmt.Sprintf("%s pod evicted", svc)
		case "FailedScheduling", "FailedMount", "FailedAttachVolume":
			rule = "k8s_warning"
			category = "pod"
			severity = "warning"
			if ev.Count >= 3 {
				severity = "critical"
			}
			title = fmt.Sprintf("%s %s", svc, ev.Reason)
		case "BackOff":
			// Avoid duplicating pod_crash if CrashLoopBackOff was already observed directly.
			if _, exists := alreadyDetected[incidentKey(namespace, svc, "pod_crash")]; exists {
				return nil
			}
			rule = "pod_crash"
			category = "pod"
			severity = "critical"
			title = fmt.Sprintf("%s container crash loop (%s)", svc, ev.Reason)
		default:
			return nil
		}

		emit(models.Incident{
			Service:    svc,
			Rule:       rule,
			Category:   category,
			Severity:   severity,
			Title:      title,
			Summary:    fmt.Sprintf("%s (%dx): %s", ev.Reason, max(1, int(ev.Count)), ev.Message),
			Value:      float64(max(1, int(ev.Count))),
			Unit:       "count",
			LastSeenAt: observed.UTC().Format(time.RFC3339),
			Evidence: models.IncidentEvidence{
				Pod:         ev.InvolvedObjectName,
				Source:      "k8s-event",
				EventReason: ev.Reason,
				LogKeyword:  "error|fail|timeout|refused",
			},
		})
		return nil
	})
}

func (d *Detector) evaluatePrometheusSignatures(
	ctx context.Context,
	namespace, window string,
	thresholds models.ThresholdSettings,
	podToWorkload map[string]string,
	knownServices map[string]string,
	emit func(models.Incident),
) (redOK bool, resOK bool) {
	type promQuery struct {
		fn func() (json.RawMessage, error)
	}
	queries := []promQuery{
		{func() (json.RawMessage, error) { return d.promClient.GetServiceRates(ctx, namespace, window) }},
		{func() (json.RawMessage, error) { return d.promClient.GetServiceErrors(ctx, namespace, window) }},
		{func() (json.RawMessage, error) { return d.promClient.GetServiceRPCErrors(ctx, namespace, window) }},
		{func() (json.RawMessage, error) {
			return d.promClient.GetClientErrorsByServer(ctx, namespace, window, knownServices)
		}},
		{func() (json.RawMessage, error) { return d.promClient.GetServiceLatency(ctx, namespace, window, "0.95") }},
		{func() (json.RawMessage, error) { return d.promClient.GetServiceRPCLatency(ctx, namespace, window, "0.95") }},
		{func() (json.RawMessage, error) {
			return d.promClient.GetClientLatencyByServer(ctx, namespace, window, "0.95")
		}},
		{func() (json.RawMessage, error) { return d.promClient.GetPodCPUUsage(ctx, namespace) }},
		{func() (json.RawMessage, error) { return d.promClient.GetPodMemoryUsage(ctx, namespace) }},
		{func() (json.RawMessage, error) { return d.promClient.GetPodCPULimits(ctx, namespace) }},
		{func() (json.RawMessage, error) { return d.promClient.GetPodMemoryLimits(ctx, namespace) }},
		{func() (json.RawMessage, error) { return d.promClient.GetClientErrorsByEdge(ctx, namespace, window) }},
	}

	raws := make([]json.RawMessage, len(queries))
	errs := make([]error, len(queries))
	var wg sync.WaitGroup
	for i, q := range queries {
		wg.Add(1)
		go func(idx int, fn func() (json.RawMessage, error)) {
			defer wg.Done()
			raws[idx], errs[idx] = fn()
		}(i, q.fn)
	}
	wg.Wait()

	redOK = errs[0] == nil && (errs[1] == nil || errs[2] == nil || errs[3] == nil)
	resOK = errs[7] == nil && errs[8] == nil && errs[9] == nil && errs[10] == nil

	rates := make(map[string]float64)
	for _, r := range prometheus.ParseMetricEntries(raws[0]) {
		if svc := prometheus.MetricServiceName(r.Metric); svc != "" {
			rates[svc] += r.FloatValue()
		}
	}

	errRates := make(map[string]float64)
	errSources := make(map[string]string)
	for _, r := range prometheus.ParseMetricEntries(raws[1]) {
		if svc := prometheus.MetricServiceName(r.Metric); svc != "" {
			if v := r.FloatValue(); v > 0 {
				errRates[svc] = v
				errSources[svc] = models.SourceMetrics
			}
		}
	}
	for _, r := range prometheus.ParseMetricEntries(raws[2]) {
		if svc := prometheus.MetricServiceName(r.Metric); svc != "" {
			if v := r.FloatValue(); v > 0 {
				errRates[svc] += v
				errSources[svc] = models.SourceMetrics
			}
		}
	}
	for _, r := range prometheus.ParseMetricEntries(raws[3]) {
		if svc := r.Metric["server_address"]; svc != "" && errRates[svc] == 0 {
			if v := r.FloatValue(); v > 0 {
				errRates[svc] = v
				errSources[svc] = models.SourceClientObserved
			}
		}
	}

	// Track the worst failing caller per target service for caller-observed errors
	// so operators can pivot directly to upstream caller logs (e.g. frontend -> adservice).
	errCaller := make(map[string]string)
	errCallerMax := make(map[string]float64)
	for _, r := range prometheus.ParseMetricEntries(raws[11]) {
		caller := prometheus.MetricServiceName(r.Metric)
		if caller == "" {
			continue
		}
		target := prometheus.ResolveRPCTarget(r.Metric["server_address"], r.Metric["rpc_method"], knownServices)
		if target == "" || target == caller {
			continue
		}
		if v := r.FloatValue(); v > errCallerMax[target] {
			errCallerMax[target] = v
			errCaller[target] = caller
		}
	}

	for svc, errRate := range errRates {
		if errRate < thresholds.ErrorRateWarning {
			continue
		}
		severity := "warning"
		thresh := thresholds.ErrorRateWarning
		if errRate >= thresholds.ErrorRateCritical {
			severity = "critical"
			thresh = thresholds.ErrorRateCritical
		}
		src := errSources[svc]
		originHint := "server-side RED metrics"
		callerSvc := ""
		logKW := "error"
		if src == models.SourceClientObserved {
			callerSvc = errCaller[svc]
			logKW = "error|deadline|timeout|refused"
			if callerSvc != "" {
				originHint = fmt.Sprintf("caller-observed client errors from %s (check caller logs if %s pod logs are clean)", callerSvc, svc)
			} else {
				originHint = "caller-observed client errors (check upstream callers if pod logs are clean)"
			}
		}
		var errBaseline float64
		if bl, err := d.GetBaselineValue(namespace, svc, "error_rate", window); err == nil && bl >= 0 {
			errBaseline = bl
		}
		emit(models.Incident{
			Service:   svc,
			Rule:      "error_rate",
			Category:  "red",
			Severity:  severity,
			Title:     fmt.Sprintf("%s error rate %.1f%%", svc, errRate*100),
			Summary:   fmt.Sprintf("Error rate %.1f%% exceeds %.1f%% threshold via %s.", errRate*100, thresh*100, originHint),
			Value:     errRate,
			Threshold: thresh,
			Unit:      "ratio",
			Evidence: models.IncidentEvidence{
				CallerService: callerSvc,
				Metric:        "error_rate",
				Source:        src,
				TraceStatus:   "error",
				LogKeyword:    logKW,
				BaselineValue: errBaseline,
			},
		})
	}

	// Latency P95 with 10s histogram extrapolation peg guard
	clientLat := make(map[string]float64)
	for _, r := range prometheus.ParseMetricEntries(raws[6]) {
		if svc := r.Metric["server_address"]; svc != "" {
			if v := r.FloatValue(); v > 0 {
				clientLat[svc] = v
			}
		}
	}

	latencies := make(map[string]float64)
	latSources := make(map[string]string)
	applyServerLatency := func(raw json.RawMessage) {
		for _, r := range prometheus.ParseMetricEntries(raw) {
			svc := prometheus.MetricServiceName(r.Metric)
			if svc == "" {
				continue
			}
			v := r.FloatValue()
			if v <= 0 {
				continue
			}
			if v >= histogramPegBoundary && clientLat[svc] > 0 && clientLat[svc] < 5.0 {
				continue
			}
			if prev := latencies[svc]; prev > 0 && v >= histogramPegBoundary && prev < histogramPegBoundary {
				continue
			}
			if latencies[svc] == 0 || (latencies[svc] >= histogramPegBoundary && v < histogramPegBoundary) {
				latencies[svc] = v
				latSources[svc] = models.SourceMetrics
			}
		}
	}
	applyServerLatency(raws[4])
	applyServerLatency(raws[5])
	for svc, v := range clientLat {
		if latencies[svc] == 0 || (latencies[svc] >= histogramPegBoundary && v < 5.0) {
			latencies[svc] = v
			latSources[svc] = models.SourceClientObserved
		}
	}

	for svc, lat := range latencies {
		if lat >= histogramPegBoundary && rates[svc] < 0.05 {
			continue
		}
		var baselineVal float64
		if bl, err := d.GetBaselineValue(namespace, svc, "latency_p95", window); err == nil && bl > 0 {
			baselineVal = bl
		}
		if lat >= thresholds.LatencyWarning {
			severity := "warning"
			thresh := thresholds.LatencyWarning
			if lat >= thresholds.LatencyCritical {
				severity = "critical"
				thresh = thresholds.LatencyCritical
			}
			summary := fmt.Sprintf("P95 latency %.0f ms exceeds %.0f ms threshold", lat*1000, thresh*1000)
			if baselineVal > 0 {
				summary += fmt.Sprintf(" (baseline: %.0f ms)", baselineVal*1000)
			}
			summary += "."
			emit(models.Incident{
				Service:   svc,
				Rule:      "latency_p95",
				Category:  "red",
				Severity:  severity,
				Title:     fmt.Sprintf("%s p95 latency %.0f ms", svc, lat*1000),
				Summary:   summary,
				Value:     lat,
				Threshold: thresh,
				Unit:      "s",
				Evidence: models.IncidentEvidence{
					Metric:        "latency_p95",
					Source:        latSources[svc],
					MinDurationMs: max(100, int(math.Round(thresh*500))),
					BaselineValue: baselineVal,
				},
			})
			continue
		}
		// Relative baseline regression: catch e.g. a 10ms service spiking to 180ms
		// even when static LatencyWarning (500ms) is higher.
		if baselineVal > 0 && lat >= 0.05 && lat >= baselineVal*3.0 {
			severity := "warning"
			thresh := baselineVal * 3.0
			if lat >= baselineVal*5.0 {
				severity = "critical"
				thresh = baselineVal * 5.0
			}
			ratio := lat / baselineVal
			emit(models.Incident{
				Service:   svc,
				Rule:      "latency_regression",
				Category:  "red",
				Severity:  severity,
				Title:     fmt.Sprintf("%s p95 latency %.1fx baseline (%.0f ms)", svc, ratio, lat*1000),
				Summary:   fmt.Sprintf("P95 latency %.0f ms is %.1fx above stored baseline (%.0f ms).", lat*1000, ratio, baselineVal*1000),
				Value:     lat,
				Threshold: thresh,
				Unit:      "s",
				Evidence: models.IncidentEvidence{
					Metric:        "latency_p95",
					Source:        latSources[svc],
					MinDurationMs: max(50, int(math.Round(lat*500))),
					BaselineValue: baselineVal,
				},
			})
		}
	}

	// Pod CPU & Memory limit saturation
	cpuUsage := podMetricMap(raws[7])
	memUsage := podMetricMap(raws[8])
	cpuLimits := podMetricMap(raws[9])
	memLimits := podMetricMap(raws[10])

	for pod, limit := range cpuLimits {
		if limit <= 0 {
			continue
		}
		usage := cpuUsage[pod]
		ratio := usage / limit
		if ratio < thresholds.CPUWarning {
			continue
		}
		svc := podServiceName(pod, podToWorkload)
		severity := "warning"
		thresh := thresholds.CPUWarning
		if ratio >= thresholds.CPUCritical {
			severity = "critical"
			thresh = thresholds.CPUCritical
		}
		emit(models.Incident{
			Service:   svc,
			Rule:      "cpu_saturation",
			Category:  "resource",
			Severity:  severity,
			Title:     fmt.Sprintf("%s CPU at %.0f%% of limit", svc, ratio*100),
			Summary:   fmt.Sprintf("Pod %s is using %.2f / %.2f CPU cores (%.0f%% >= %.0f%% limit threshold).", pod, usage, limit, ratio*100, thresh*100),
			Value:     ratio,
			Threshold: thresh,
			Unit:      "ratio",
			Evidence: models.IncidentEvidence{
				Pod:    pod,
				Metric: "cpu_saturation",
				Source: models.SourceMetrics,
			},
		})
	}

	for pod, limit := range memLimits {
		if limit <= 0 {
			continue
		}
		usage := memUsage[pod]
		ratio := usage / limit
		if ratio < thresholds.MemoryWarning {
			continue
		}
		svc := podServiceName(pod, podToWorkload)
		severity := "warning"
		thresh := thresholds.MemoryWarning
		if ratio >= thresholds.MemoryCritical {
			severity = "critical"
			thresh = thresholds.MemoryCritical
		}
		emit(models.Incident{
			Service:   svc,
			Rule:      "memory_saturation",
			Category:  "resource",
			Severity:  severity,
			Title:     fmt.Sprintf("%s memory at %.0f%% of limit", svc, ratio*100),
			Summary:   fmt.Sprintf("Pod %s is using %.0f / %.0f MiB memory (%.0f%% >= %.0f%% limit threshold).", pod, usage/(1024*1024), limit/(1024*1024), ratio*100, thresh*100),
			Value:     ratio,
			Threshold: thresh,
			Unit:      "ratio",
			Evidence: models.IncidentEvidence{
				Pod:        pod,
				Metric:     "memory_saturation",
				Source:     models.SourceMetrics,
				LogKeyword: "oom|memory",
			},
		})
	}

	return redOK, resOK
}

func (d *Detector) GetBaselineValue(namespace, service, metric, window string) (float64, error) {
	if d.store == nil {
		return 0, nil
	}
	var bl models.Baseline
	if err := d.store.Get(fmt.Sprintf("baseline:%s:%s:%s:%s", namespace, service, metric, window), &bl); err != nil {
		return 0, err
	}
	return bl.Value, nil
}

// ListIncidents returns persisted statistical incidents, optionally filtered by
// namespace, status, and severity, ordered by status priority then recency.
func (d *Detector) ListIncidents(namespace, status, severity string, limit int) ([]models.Incident, error) {
	if d.store == nil {
		return []models.Incident{}, nil
	}
	prefix := incidentKeyPrefix
	if namespace != "" {
		prefix = incidentKeyPrefix + namespace + ":"
	}
	raw, err := d.store.List(prefix)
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
	sortIncidents(incidents)
	if limit > 0 && len(incidents) > limit {
		incidents = incidents[:limit]
	}
	return incidents, nil
}

// UpdateIncidentStatus transitions a persisted incident to "acknowledged" or "resolved".
func (d *Detector) UpdateIncidentStatus(id, nextStatus string) (*models.Incident, error) {
	if d.store == nil {
		return nil, fmt.Errorf("storage not initialized")
	}
	parts := strings.SplitN(id, ":", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, fmt.Errorf("invalid incident id %q", id)
	}
	key := incidentKey(parts[0], parts[1], parts[2])
	var inc models.Incident
	if err := d.store.Get(key, &inc); err != nil {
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
	if err := d.store.SetWithTTL(key, inc, storage.DefaultRetentionTTL); err != nil {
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

func podMetricMap(raw json.RawMessage) map[string]float64 {
	entries := prometheus.ParseMetricEntries(raw)
	out := make(map[string]float64, len(entries))
	for _, e := range entries {
		if pod := prometheus.ExtractPodName(e.Metric); pod != "" {
			out[pod] = e.FloatValue()
		}
	}
	return out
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
