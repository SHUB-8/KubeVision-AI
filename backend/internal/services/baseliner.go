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
	wg.Add(2)
	go func() {
		defer wg.Done()
		redSnap, redErr = b.promClient.FetchWorkloadRED(ctx, namespace, window, prometheus.WorkloadREDOptions{
			Quantiles: []string{"0.5", "0.95", "0.99"},
		})
	}()
	go func() {
		defer wg.Done()
		epTel, _ = b.promClient.FetchNamespaceEndpointMetrics(ctx, namespace, window)
	}()
	wg.Wait()

	if redErr != nil {
		return fmt.Errorf("failed to get rates: %w", redErr)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	const ewmaAlpha = 0.2
	pending := make([]models.Baseline, 0, 64)
	save := func(service, endpoint, metric string, value float64) error {
		if frozenServices[service] {
			return nil
		}
		v, ok := finiteMetric(value)
		if !ok {
			return nil
		}
		if endpoint == "" {
			endpoint = "/"
		}
		if !opts.Force {
			if prev, hasPrev := existingBaselines[service+"\x00"+endpoint+"\x00"+metric]; hasPrev && prev > 0 {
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
		return nil
	}

	// 1. Workload-level norms ("/") via shared WorkloadRED aggregator
	workloads := AggregateWorkloadRED(redSnap)
	for svc, w := range workloads {
		if w.Rate > 0 || w.RateSource != "" {
			if err := save(svc, "/", "rate", w.Rate); err != nil {
				return fmt.Errorf("failed to store baseline: %w", err)
			}
		}
		if err := save(svc, "/", "error_rate", w.ErrorRate); err != nil {
			return fmt.Errorf("failed to store error baseline: %w", err)
		}
		for q, lat := range w.Latencies {
			if lat.Value > 0 {
				if err := save(svc, "/", quantileMetricName(q), lat.Value); err != nil {
					return fmt.Errorf("failed to store baseline: %w", err)
				}
			}
		}
	}

	// 2. Per-endpoint rates, error rates, and latency quantiles (HTTP + gRPC)
	type epKey struct{ svc, ep string }
	epErrRates := make(map[epKey]float64)

	saveEndpointRates := func(entries []prometheus.VectorResult, format func(map[string]string) string) error {
		for _, r := range entries {
			svc := prometheus.MetricServiceName(r.Metric)
			ep := format(r.Metric)
			if svc == "" || ep == "" || isHealthEndpoint(ep) {
				continue
			}
			epErrRates[epKey{svc, ep}] = 0
			if err := save(svc, ep, "rate", r.FloatValue()); err != nil {
				return err
			}
		}
		return nil
	}
	collectEndpointErrors := func(entries []prometheus.VectorResult, format func(map[string]string) string) {
		for _, r := range entries {
			svc := prometheus.MetricServiceName(r.Metric)
			ep := format(r.Metric)
			if svc == "" || ep == "" || isHealthEndpoint(ep) {
				continue
			}
			if v, ok := finiteMetric(r.FloatValue()); ok {
				epErrRates[epKey{svc, ep}] = v
			}
		}
	}

	if err := saveEndpointRates(epTel.HTTPRates, formatHTTPEndpointName); err != nil {
		return fmt.Errorf("failed to store endpoint rate baseline: %w", err)
	}
	collectEndpointErrors(epTel.HTTPErrors, formatHTTPEndpointName)

	if err := saveEndpointRates(epTel.RPCRates, formatRPCEndpointName); err != nil {
		return fmt.Errorf("failed to store RPC endpoint rate baseline: %w", err)
	}
	collectEndpointErrors(epTel.RPCErrors, formatRPCEndpointName)

	for k, v := range epErrRates {
		if err := save(k.svc, k.ep, "error_rate", v); err != nil {
			return fmt.Errorf("failed to store endpoint error baseline: %w", err)
		}
	}

	saveEndpointLatencies := func(entries []prometheus.VectorResult, format func(map[string]string) string, metricName string) error {
		for _, r := range entries {
			svc := prometheus.MetricServiceName(r.Metric)
			ep := format(r.Metric)
			if svc == "" || ep == "" || isHealthEndpoint(ep) {
				continue
			}
			if v := r.FloatValue(); v > 0 {
				if err := save(svc, ep, metricName, v); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, qs := range epTel.Quantiles {
		metricName := quantileMetricName(qs.Quantile)
		if err := saveEndpointLatencies(qs.HTTP, formatHTTPEndpointName, metricName); err != nil {
			return fmt.Errorf("failed to store HTTP endpoint latency baseline: %w", err)
		}
		if err := saveEndpointLatencies(qs.RPC, formatRPCEndpointName, metricName); err != nil {
			return fmt.Errorf("failed to store RPC endpoint latency baseline: %w", err)
		}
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
