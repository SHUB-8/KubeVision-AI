package services

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/internal/storage"
	"github.com/kubevision/backend/models"
)

type Baseliner struct {
	store      *storage.Store
	promClient *prometheus.Client
}

func NewBaseliner(store *storage.Store, promClient *prometheus.Client) *Baseliner {
	return &Baseliner{store: store, promClient: promClient}
}

func baselineKey(namespace, service, endpoint, metric, window string) string {
	if endpoint == "" || endpoint == "/" {
		return fmt.Sprintf("baseline:%s:%s:%s:%s", namespace, service, metric, window)
	}
	return fmt.Sprintf("baseline:%s:%s:ep:%s:%s:%s", namespace, service, endpoint, metric, window)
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

func (b *Baseliner) CalculateBaselines(ctx context.Context, namespace, window string) error {
	if window == "" {
		window = models.DefaultWindow
	}
	if ctx == nil {
		ctx = context.Background()
	}

	rateData, err := b.promClient.GetServiceRates(ctx, namespace, window)
	if err != nil {
		return fmt.Errorf("failed to get rates: %w", err)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	save := func(service, endpoint, metric string, value float64) error {
		v, ok := finiteMetric(value)
		if !ok {
			return nil
		}
		if endpoint == "" {
			endpoint = "/"
		}
		bl := models.Baseline{
			Namespace: namespace,
			Service:   service,
			Endpoint:  endpoint,
			Metric:    metric,
			Value:     v,
			Window:    window,
			UpdatedAt: nowStr,
		}
		return b.store.SetWithTTL(baselineKey(namespace, service, endpoint, metric, window), bl, storage.DefaultRetentionTTL)
	}

	quantiles := []struct {
		name, value string
	}{
		{"p50", "0.5"},
		{"p95", "0.95"},
		{"p99", "0.99"},
	}

	// Fetch service-level error rates + 3 latency quantiles + per-endpoint rates/errors/latencies in parallel.
	results := prometheus.FetchParallel(
		func() (json.RawMessage, error) { return b.promClient.GetServiceErrors(ctx, namespace, window) },
		func() (json.RawMessage, error) { return b.promClient.GetServiceRPCErrors(ctx, namespace, window) },
		func() (json.RawMessage, error) { return b.promClient.GetClientErrorsByServer(ctx, namespace, window, nil) },
		func() (json.RawMessage, error) { return b.promClient.GetNamespaceHTTPEndpointRates(ctx, namespace, window) },
		func() (json.RawMessage, error) { return b.promClient.GetNamespaceHTTPEndpointErrors(ctx, namespace, window) },
		func() (json.RawMessage, error) { return b.promClient.GetNamespaceRPCEndpointRates(ctx, namespace, window) },
		func() (json.RawMessage, error) { return b.promClient.GetNamespaceRPCEndpointErrors(ctx, namespace, window) },
		// 7..15: 3 quantiles x (HTTP svc, RPC svc, Client svc)
		func() (json.RawMessage, error) { return b.promClient.GetServiceLatency(ctx, namespace, window, "0.5") },
		func() (json.RawMessage, error) { return b.promClient.GetServiceRPCLatency(ctx, namespace, window, "0.5") },
		func() (json.RawMessage, error) { return b.promClient.GetClientLatencyByServer(ctx, namespace, window, "0.5") },
		func() (json.RawMessage, error) { return b.promClient.GetServiceLatency(ctx, namespace, window, "0.95") },
		func() (json.RawMessage, error) { return b.promClient.GetServiceRPCLatency(ctx, namespace, window, "0.95") },
		func() (json.RawMessage, error) { return b.promClient.GetClientLatencyByServer(ctx, namespace, window, "0.95") },
		func() (json.RawMessage, error) { return b.promClient.GetServiceLatency(ctx, namespace, window, "0.99") },
		func() (json.RawMessage, error) { return b.promClient.GetServiceRPCLatency(ctx, namespace, window, "0.99") },
		func() (json.RawMessage, error) { return b.promClient.GetClientLatencyByServer(ctx, namespace, window, "0.99") },
		// 16..21: 3 quantiles x (HTTP ep, RPC ep)
		func() (json.RawMessage, error) {
			return b.promClient.GetNamespaceHTTPEndpointLatency(ctx, namespace, window, "0.5")
		},
		func() (json.RawMessage, error) {
			return b.promClient.GetNamespaceRPCEndpointLatency(ctx, namespace, window, "0.5")
		},
		func() (json.RawMessage, error) {
			return b.promClient.GetNamespaceHTTPEndpointLatency(ctx, namespace, window, "0.95")
		},
		func() (json.RawMessage, error) {
			return b.promClient.GetNamespaceRPCEndpointLatency(ctx, namespace, window, "0.95")
		},
		func() (json.RawMessage, error) {
			return b.promClient.GetNamespaceHTTPEndpointLatency(ctx, namespace, window, "0.99")
		},
		func() (json.RawMessage, error) {
			return b.promClient.GetNamespaceRPCEndpointLatency(ctx, namespace, window, "0.99")
		},
	)

	// 1. Service-level rate & error_rate norms ("/")
	serviceRates := make(map[string]float64)
	for _, r := range prometheus.ParseMetricEntries(rateData) {
		svc := prometheus.MetricServiceName(r.Metric)
		if svc == "" {
			continue
		}
		if v, ok := finiteMetric(r.FloatValue()); ok {
			serviceRates[svc] = v
			if err := save(svc, "/", "rate", v); err != nil {
				return fmt.Errorf("failed to store baseline: %w", err)
			}
		}
	}

	serviceErrRates := make(map[string]float64)
	for svc := range serviceRates {
		serviceErrRates[svc] = 0
	}
	for _, r := range prometheus.ParseMetricEntries(results[0]) {
		if svc := prometheus.MetricServiceName(r.Metric); svc != "" {
			if v, ok := finiteMetric(r.FloatValue()); ok {
				serviceErrRates[svc] = v
			}
		}
	}
	for _, r := range prometheus.ParseMetricEntries(results[1]) {
		if svc := prometheus.MetricServiceName(r.Metric); svc != "" {
			if v, ok := finiteMetric(r.FloatValue()); ok {
				serviceErrRates[svc] += v
			}
		}
	}
	for _, r := range prometheus.ParseMetricEntries(results[2]) {
		if svc := r.Metric["server_address"]; svc != "" && serviceErrRates[svc] == 0 {
			if v, ok := finiteMetric(r.FloatValue()); ok && v > 0 {
				serviceErrRates[svc] = v
			}
		}
	}
	for svc, v := range serviceErrRates {
		if err := save(svc, "/", "error_rate", v); err != nil {
			return fmt.Errorf("failed to store error baseline: %w", err)
		}
	}

	// 2. Service-level latency quantiles ("/")
	for i, q := range quantiles {
		base := 7 + i*3
		svcLatencies := make(map[string]float64)
		for _, r := range prometheus.ParseMetricEntries(results[base]) {
			if svc := prometheus.MetricServiceName(r.Metric); svc != "" {
				if v, ok := finiteMetric(r.FloatValue()); ok && v > 0 {
					svcLatencies[svc] = v
				}
			}
		}
		for _, r := range prometheus.ParseMetricEntries(results[base+1]) {
			if svc := prometheus.MetricServiceName(r.Metric); svc != "" && svcLatencies[svc] == 0 {
				if v, ok := finiteMetric(r.FloatValue()); ok && v > 0 {
					svcLatencies[svc] = v
				}
			}
		}
		for _, r := range prometheus.ParseMetricEntries(results[base+2]) {
			if serverAddr := r.Metric["server_address"]; serverAddr != "" && svcLatencies[serverAddr] == 0 {
				if v, ok := finiteMetric(r.FloatValue()); ok && v > 0 {
					svcLatencies[serverAddr] = v
				}
			}
		}
		for svc, value := range svcLatencies {
			if err := save(svc, "/", fmt.Sprintf("latency_%s", q.name), value); err != nil {
				return fmt.Errorf("failed to store baseline: %w", err)
			}
		}
	}

	// 3. Per-endpoint rates & error rates (HTTP + gRPC)
	type epKey struct{ svc, ep string }
	epErrRates := make(map[epKey]float64)

	for _, r := range prometheus.ParseMetricEntries(results[3]) {
		svc := prometheus.MetricServiceName(r.Metric)
		ep := formatHTTPEndpointName(r.Metric)
		if svc == "" || ep == "" || isHealthEndpoint(ep) {
			continue
		}
		epErrRates[epKey{svc, ep}] = 0
		if err := save(svc, ep, "rate", r.FloatValue()); err != nil {
			return fmt.Errorf("failed to store endpoint rate baseline: %w", err)
		}
	}
	for _, r := range prometheus.ParseMetricEntries(results[4]) {
		svc := prometheus.MetricServiceName(r.Metric)
		ep := formatHTTPEndpointName(r.Metric)
		if svc == "" || ep == "" || isHealthEndpoint(ep) {
			continue
		}
		if v, ok := finiteMetric(r.FloatValue()); ok {
			epErrRates[epKey{svc, ep}] = v
		}
	}
	for _, r := range prometheus.ParseMetricEntries(results[5]) {
		svc := prometheus.MetricServiceName(r.Metric)
		ep := formatRPCEndpointName(r.Metric)
		if svc == "" || ep == "" || isHealthEndpoint(ep) {
			continue
		}
		epErrRates[epKey{svc, ep}] = 0
		if err := save(svc, ep, "rate", r.FloatValue()); err != nil {
			return fmt.Errorf("failed to store RPC endpoint rate baseline: %w", err)
		}
	}
	for _, r := range prometheus.ParseMetricEntries(results[6]) {
		svc := prometheus.MetricServiceName(r.Metric)
		ep := formatRPCEndpointName(r.Metric)
		if svc == "" || ep == "" || isHealthEndpoint(ep) {
			continue
		}
		if v, ok := finiteMetric(r.FloatValue()); ok {
			epErrRates[epKey{svc, ep}] = v
		}
	}
	for k, v := range epErrRates {
		if err := save(k.svc, k.ep, "error_rate", v); err != nil {
			return fmt.Errorf("failed to store endpoint error baseline: %w", err)
		}
	}

	// 4. Per-endpoint latency quantiles (HTTP + gRPC)
	for i, q := range quantiles {
		base := 16 + i*2
		metricName := fmt.Sprintf("latency_%s", q.name)
		for _, r := range prometheus.ParseMetricEntries(results[base]) {
			svc := prometheus.MetricServiceName(r.Metric)
			ep := formatHTTPEndpointName(r.Metric)
			if svc == "" || ep == "" || isHealthEndpoint(ep) {
				continue
			}
			if v := r.FloatValue(); v > 0 {
				if err := save(svc, ep, metricName, v); err != nil {
					return fmt.Errorf("failed to store HTTP endpoint latency baseline: %w", err)
				}
			}
		}
		for _, r := range prometheus.ParseMetricEntries(results[base+1]) {
			svc := prometheus.MetricServiceName(r.Metric)
			ep := formatRPCEndpointName(r.Metric)
			if svc == "" || ep == "" || isHealthEndpoint(ep) {
				continue
			}
			if v := r.FloatValue(); v > 0 {
				if err := save(svc, ep, metricName, v); err != nil {
					return fmt.Errorf("failed to store RPC endpoint latency baseline: %w", err)
				}
			}
		}
	}

	return nil
}

func isHealthEndpoint(ep string) bool {
	lower := strings.ToLower(ep)
	return strings.Contains(lower, "health") || strings.Contains(lower, "_healthz") || strings.Contains(lower, "traceservice/export")
}

func (b *Baseliner) GetBaselines(namespace, service, window string) ([]models.Baseline, error) {
	prefix := fmt.Sprintf("baseline:%s:%s:", namespace, service)
	if namespace == "" {
		prefix = "baseline:"
	}
	data, err := b.store.List(prefix)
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

// finiteMetric guards baseline values: Prometheus can report NaN or +Inf for
// empty histograms and division blowups, and neither survives a JSON round
// trip through the UI. Anything non-finite is treated as no data.
func finiteMetric(v float64) (float64, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}
