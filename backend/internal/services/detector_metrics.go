package services

import (
	"context"
	"fmt"
	"math"

	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/models"
)

func (d *Detector) evaluatePrometheusSignatures(
	ctx context.Context,
	namespace, window string,
	thresholds models.ThresholdSettings,
	podToWorkload map[string]string,
	knownServices map[string]string,
	emit func(models.Incident),
) (redErrorsOK bool, redLatencyOK bool, resOK bool) {
	podRes, _ := d.promClient.FetchPodResources(ctx, namespace)
	return d.evaluatePrometheusSignaturesWithPodResources(
		ctx, namespace, window, thresholds, podToWorkload, knownServices, podRes, emit,
	)
}

func (d *Detector) evaluatePrometheusSignaturesWithPodResources(
	ctx context.Context,
	namespace, window string,
	thresholds models.ThresholdSettings,
	podToWorkload map[string]string,
	knownServices map[string]string,
	podRes prometheus.PodResources,
	emit func(models.Incident),
) (redErrorsOK bool, redLatencyOK bool, resOK bool) {
	redSnap, _ := d.promClient.FetchWorkloadRED(ctx, namespace, window, prometheus.WorkloadREDOptions{
		KnownServices:     knownServices,
		Quantiles:         []string{"0.95"},
		IncludeEdgeErrors: true,
	})

	redErrorsOK = redSnap.ErrorsOK
	redLatencyOK = redSnap.LatencyOK
	resOK = podRes.OK

	workloads := AggregateWorkloadRED(redSnap)

	errCaller := worstFailingCallers(redSnap.ClientEdgeErrors, knownServices)
	for svc, w := range workloads {
		d.evaluateErrorRate(namespace, window, svc, w, thresholds, errCaller[svc], emit)
		d.evaluateLatency(namespace, window, svc, w, thresholds, emit)
	}

	evaluateResourceSaturation(
		podRes.CPUUsage, podRes.CPULimits, thresholds.CPUWarning, thresholds.CPUCritical,
		"cpu_saturation", "CPU", "", podToWorkload,
		func(usage, limit float64) string {
			return fmt.Sprintf("%.2f / %.2f CPU cores", usage, limit)
		},
		emit,
	)
	evaluateResourceSaturation(
		podRes.MemoryUsage, podRes.MemoryLimits, thresholds.MemoryWarning, thresholds.MemoryCritical,
		"memory_saturation", "memory", "oom|memory", podToWorkload,
		func(usage, limit float64) string {
			return fmt.Sprintf("%.0f / %.0f MiB memory", usage/(1024*1024), limit/(1024*1024))
		},
		emit,
	)

	return redErrorsOK, redLatencyOK, resOK
}

func worstFailingCallers(entries []prometheus.VectorResult, knownServices map[string]string) map[string]string {
	errCaller := make(map[string]string)
	errCallerMax := make(map[string]float64)
	for _, r := range entries {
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
	return errCaller
}

func (d *Detector) evaluateErrorRate(
	namespace, window, svc string,
	w *WorkloadRED,
	thresholds models.ThresholdSettings,
	caller string,
	emit func(models.Incident),
) {
	if w.ErrorRate < thresholds.ErrorRateWarning {
		return
	}
	severity := "warning"
	thresh := thresholds.ErrorRateWarning
	if w.ErrorRate >= thresholds.ErrorRateCritical {
		severity = "critical"
		thresh = thresholds.ErrorRateCritical
	}
	originHint := "server-side RED metrics"
	callerSvc := ""
	logKW := "error"
	if w.ErrorRateSource == models.SourceClientObserved {
		callerSvc = caller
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
		Title:     fmt.Sprintf("%s error rate %.1f%%", svc, w.ErrorRate*100),
		Summary:   fmt.Sprintf("Error rate %.1f%% exceeds %.1f%% threshold via %s.", w.ErrorRate*100, thresh*100, originHint),
		Value:     w.ErrorRate,
		Threshold: thresh,
		Unit:      "ratio",
		Evidence: models.IncidentEvidence{
			CallerService: callerSvc,
			Metric:        "error_rate",
			Source:        w.ErrorRateSource,
			TraceStatus:   "error",
			LogKeyword:    logKW,
			BaselineValue: errBaseline,
		},
	})
}

func (d *Detector) evaluateLatency(
	namespace, window, svc string,
	w *WorkloadRED,
	thresholds models.ThresholdSettings,
	emit func(models.Incident),
) {
	p95 := w.Latency("0.95")
	if p95.Value <= 0 || (p95.Value >= histogramPegBoundary && w.Rate < 0.05) {
		return
	}
	var baselineVal float64
	if bl, err := d.GetBaselineValue(namespace, svc, "latency_p95", window); err == nil && bl > 0 {
		baselineVal = bl
	}
	if p95.Value >= thresholds.LatencyWarning {
		severity := "warning"
		thresh := thresholds.LatencyWarning
		if p95.Value >= thresholds.LatencyCritical {
			severity = "critical"
			thresh = thresholds.LatencyCritical
		}
		summary := fmt.Sprintf("P95 latency %.0f ms exceeds %.0f ms threshold", p95.Value*1000, thresh*1000)
		if baselineVal > 0 {
			summary += fmt.Sprintf(" (baseline: %.0f ms)", baselineVal*1000)
		}
		summary += "."
		emit(models.Incident{
			Service:   svc,
			Rule:      "latency_p95",
			Category:  "red",
			Severity:  severity,
			Title:     fmt.Sprintf("%s p95 latency %.0f ms", svc, p95.Value*1000),
			Summary:   summary,
			Value:     p95.Value,
			Threshold: thresh,
			Unit:      "s",
			Evidence: models.IncidentEvidence{
				Metric:        "latency_p95",
				Source:        p95.Source,
				MinDurationMs: max(100, int(math.Round(thresh*500))),
				BaselineValue: baselineVal,
			},
		})
		return
	}
	if baselineVal > 0 && p95.Value >= 0.05 && p95.Value >= baselineVal*3.0 {
		severity := "warning"
		thresh := baselineVal * 3.0
		if p95.Value >= baselineVal*5.0 {
			severity = "critical"
			thresh = baselineVal * 5.0
		}
		ratio := p95.Value / baselineVal
		emit(models.Incident{
			Service:   svc,
			Rule:      "latency_regression",
			Category:  "red",
			Severity:  severity,
			Title:     fmt.Sprintf("%s p95 latency %.1fx baseline (%.0f ms)", svc, ratio, p95.Value*1000),
			Summary:   fmt.Sprintf("P95 latency %.0f ms is %.1fx above stored baseline (%.0f ms).", p95.Value*1000, ratio, baselineVal*1000),
			Value:     p95.Value,
			Threshold: thresh,
			Unit:      "s",
			Evidence: models.IncidentEvidence{
				Metric:        "latency_p95",
				Source:        p95.Source,
				MinDurationMs: max(50, int(math.Round(p95.Value*500))),
				BaselineValue: baselineVal,
			},
		})
	}
}

func evaluateResourceSaturation(
	usageMap, limitMap map[string]float64,
	warnThresh, critThresh float64,
	rule, label, logKeyword string,
	podToWorkload map[string]string,
	formatUsage func(usage, limit float64) string,
	emit func(models.Incident),
) {
	for pod, limit := range limitMap {
		if limit <= 0 {
			continue
		}
		usage := usageMap[pod]
		ratio := usage / limit
		if ratio < warnThresh {
			continue
		}
		svc := podServiceName(pod, podToWorkload)
		severity := "warning"
		thresh := warnThresh
		if ratio >= critThresh {
			severity = "critical"
			thresh = critThresh
		}
		emit(models.Incident{
			Service:   svc,
			Rule:      rule,
			Category:  "resource",
			Severity:  severity,
			Title:     fmt.Sprintf("%s %s at %.0f%% of limit", svc, label, ratio*100),
			Summary:   fmt.Sprintf("Pod %s is using %s (%.0f%% >= %.0f%% limit threshold).", pod, formatUsage(usage, limit), ratio*100, thresh*100),
			Value:     ratio,
			Threshold: thresh,
			Unit:      "ratio",
			Evidence: models.IncidentEvidence{
				Pod:        pod,
				Metric:     rule,
				Source:     models.SourceMetrics,
				LogKeyword: logKeyword,
			},
		})
	}
}
