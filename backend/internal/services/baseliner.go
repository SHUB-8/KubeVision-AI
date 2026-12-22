package services

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/internal/storage"
	"github.com/kubevision/backend/models"
)

type Baseliner struct {
	store      *storage.Store
	promClient prometheus.MetricsReader
}

type BaselineOptions struct {
	Force bool
}

func NewBaseliner(store *storage.Store, promClient prometheus.MetricsReader) *Baseliner {
	if isNilValue(promClient) {
		promClient = nil
	}
	return &Baseliner{store: store, promClient: promClient}
}

func formatHTTPEndpointName(metric map[string]string) string {
	route := strings.TrimSpace(metric["http_route"])
	method := strings.TrimSpace(metric["http_request_method"])
	if route == "" && method == "" {
		return ""
	}
	if method == "" {
		return route
	}
	if route == "" {
		return method
	}
	return method + " " + route
}

func formatRPCEndpointName(metric map[string]string) string {
	method := strings.TrimSpace(metric["rpc_method"])
	if method == "" || method == "_OTHER" {
		return ""
	}
	return method
}

func quantileMetricName(q string) string {
	switch q {
	case "0.5":
		return "latency_p50"
	case "0.95":
		return "latency_p95"
	case "0.99":
		return "latency_p99"
	default:
		return "latency_" + q
	}
}

func (b *Baseliner) CalculateBaselines(ctx context.Context, namespace, window string) error {
	return b.CalculateBaselinesWithOptions(ctx, namespace, window, BaselineOptions{})
}

func (b *Baseliner) CalculateBaselinesWithOptions(ctx context.Context, namespace, window string, opts BaselineOptions) error {
	if b.promClient == nil || b.store == nil {
		return nil
	}
	if window == "" {
		window = models.DefaultWindow
	}
	if ctx == nil {
		ctx = context.Background()
	}

	frozenServices := make(map[string]bool)
	existingBaselines := make(map[string]float64)
	if !opts.Force {
		if incidents, err := b.store.LoadNamespaceIncidents(namespace); err == nil {
			for _, inc := range incidents {
				if inc.Category == "red" && (inc.Status == "active" || inc.Status == "acknowledged") {
					frozenServices[inc.Service] = true
				}
			}
		}
		if existing, err := b.store.ListBaselines(namespace, "", window); err == nil {
			for _, bl := range existing {
				ep := bl.Endpoint
				if ep == "" {
					ep = "/"
				}
				existingBaselines[bl.Service+"\x00"+ep+"\x00"+bl.Metric] = bl.Value
			}
		}
	}

	var (
		redSnap prometheus.WorkloadREDSnapshot
		redErr  error
		epTel   prometheus.NamespaceEndpointTelemetry
		wg      sync.WaitGroup
	)
	wg.Go(func() {
		redSnap, redErr = b.promClient.FetchWorkloadRED(ctx, namespace, window, prometheus.WorkloadREDOptions{
			Quantiles: []string{"0.5", "0.95", "0.99"},
		})
	})
	wg.Go(func() {
		epTel, _ = b.promClient.FetchNamespaceEndpointMetrics(ctx, namespace, window)
	})
	wg.Wait()

	if redErr != nil {
		return fmt.Errorf("failed to get rates: %w", redErr)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	const ewmaAlpha = 0.2
	pending := make([]models.Baseline, 0, 64)
	save := func(service, endpoint, metric string, value float64) {
		if frozenServices[service] {
			return
		}
		v, ok := finiteMetric(value)
		if !ok {
			return
		}
		if endpoint == "" {
			endpoint = "/"
		}
		if !opts.Force {
			if prev, hasPrev := existingBaselines[service+"\x00"+endpoint+"\x00"+metric]; hasPrev && prev >= 0 {
				v = ewmaAlpha*v + (1-ewmaAlpha)*prev
			}
		}
		pending = append(pending, models.Baseline{
			Namespace: namespace,
			Service:   service,
			Endpoint:  endpoint,
			Metric:    metric,
			Value:     v,
			Window:    window,
			UpdatedAt: nowStr,
		})
	}

	// 1. Workload-level norms ("/") via shared WorkloadRED aggregator
	workloads := AggregateWorkloadRED(redSnap)
	for svc, w := range workloads {
		if w.Rate > 0 || w.RateSource != "" {
			save(svc, "/", "rate", w.Rate)
		}
		if w.Rate > 0 {
			save(svc, "/", "error_rate", w.ErrorRate)
		}
		for q, lat := range w.Latencies {
			if lat.Value > 0 {
				save(svc, "/", quantileMetricName(q), lat.Value)
			}
		}
	}

	// 2. Per-endpoint rates, error rates, and latency quantiles (HTTP + gRPC)
	type epKey struct{ svc, ep string }
	epRates := make(map[epKey]float64)
	epErrRates := make(map[epKey]float64)

	saveEndpointRates := func(entries []prometheus.VectorResult, format func(map[string]string) string) {
		for _, r := range entries {
			svc := prometheus.MetricServiceName(r.Metric)
			ep := format(r.Metric)
			if svc == "" || ep == "" || isHealthEndpoint(ep) {
				continue
			}
			rate, ok := r.TryFloatValue()
			if !ok {
				continue
			}
			k := epKey{svc, ep}
			epRates[k] += rate
			if rate > 0 {
				epErrRates[k] = 0
			}
			save(svc, ep, "rate", rate)
		}
	}
	collectEndpointErrors := func(entries []prometheus.VectorResult, format func(map[string]string) string) {
		for _, r := range entries {
			svc := prometheus.MetricServiceName(r.Metric)
			ep := format(r.Metric)
			if svc == "" || ep == "" || isHealthEndpoint(ep) {
				continue
			}
			k := epKey{svc, ep}
			if epRates[k] <= 0 {
				continue
			}
			if v, ok := r.TryFloatValue(); ok && v >= 0 {
				epErrRates[k] = v
			}
		}
	}

	saveEndpointRates(epTel.HTTPRates, formatHTTPEndpointName)
	collectEndpointErrors(epTel.HTTPErrors, formatHTTPEndpointName)

	saveEndpointRates(epTel.RPCRates, formatRPCEndpointName)
	collectEndpointErrors(epTel.RPCErrors, formatRPCEndpointName)

	for k, v := range epErrRates {
		if epRates[k] > 0 {
			save(k.svc, k.ep, "error_rate", v)
		}
	}

	saveEndpointLatencies := func(entries []prometheus.VectorResult, format func(map[string]string) string, metricName string) {
		for _, r := range entries {
			svc := prometheus.MetricServiceName(r.Metric)
			ep := format(r.Metric)
			if svc == "" || ep == "" || isHealthEndpoint(ep) {
				continue
			}
			if v := r.FloatValue(); v > 0 {
				save(svc, ep, metricName, v)
			}
		}
	}
	for _, qs := range epTel.Quantiles {
		metricName := quantileMetricName(qs.Quantile)
		saveEndpointLatencies(qs.HTTP, formatHTTPEndpointName, metricName)
		saveEndpointLatencies(qs.RPC, formatRPCEndpointName, metricName)
	}

	if err := b.store.SaveBaselinesBatch(pending); err != nil {
		return fmt.Errorf("failed to store baselines batch: %w", err)
	}
	return nil
}

func isHealthEndpoint(ep string) bool {
	lower := strings.ToLower(ep)
	return strings.Contains(lower, "health") || strings.Contains(lower, "_healthz") || strings.Contains(lower, "traceservice/export")
}

func (b *Baseliner) GetBaselines(namespace, service, window string) ([]models.Baseline, error) {
	return b.store.ListBaselines(namespace, service, window)
}

func finiteMetric(v float64) (float64, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}
