package services

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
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

	var rateResults []prometheus.VectorResult
	if err := json.Unmarshal(rateData, &rateResults); err == nil {
		for _, r := range rateResults {
			svc := prometheus.MetricServiceName(r.Metric)
			if svc == "" {
				continue
			}
			value, ok := finiteMetric(r.FloatValue())
			if !ok {
				continue
			}
			key := fmt.Sprintf("baseline:%s:%s:rate:%s", namespace, svc, window)
			baseline := models.Baseline{
				Namespace: namespace,
				Service:   svc,
				Endpoint:  "/",
				Metric:    "rate",
				Value:     value,
				Window:    window,
				UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			}
			if err := b.store.SetWithTTL(key, baseline, storage.DefaultRetentionTTL); err != nil {
				return fmt.Errorf("failed to store baseline: %w", err)
			}
		}
	}

	quantiles := []struct {
		name, value string
	}{
		{"p50", "0.5"},
		{"p95", "0.95"},
		{"p99", "0.99"},
	}

	for _, q := range quantiles {
		latencyData, _ := b.promClient.GetServiceLatency(ctx, namespace, window, q.value)
		rpcLatencyData, _ := b.promClient.GetServiceRPCLatency(ctx, namespace, window, q.value)
		clientLatencyData, _ := b.promClient.GetClientLatencyByServer(ctx, namespace, window, q.value)

		svcLatencies := make(map[string]float64)
		// 1. HTTP server latency
		for _, r := range prometheus.ParseMetricEntries(latencyData) {
			if svc := prometheus.MetricServiceName(r.Metric); svc != "" {
				if v, ok := finiteMetric(r.FloatValue()); ok && v > 0 {
					svcLatencies[svc] = v
				}
			}
		}
		// 2. gRPC server latency (for services without HTTP latency)
		for _, r := range prometheus.ParseMetricEntries(rpcLatencyData) {
			if svc := prometheus.MetricServiceName(r.Metric); svc != "" && svcLatencies[svc] == 0 {
				if v, ok := finiteMetric(r.FloatValue()); ok && v > 0 {
					svcLatencies[svc] = v
				}
			}
		}
		// 3. Caller-observed latency (for datastores or uninstrumented servers)
		for _, r := range prometheus.ParseMetricEntries(clientLatencyData) {
			if serverAddr := r.Metric["server_address"]; serverAddr != "" && svcLatencies[serverAddr] == 0 {
				if v, ok := finiteMetric(r.FloatValue()); ok && v > 0 {
					svcLatencies[serverAddr] = v
				}
			}
		}

		for svc, value := range svcLatencies {
			key := fmt.Sprintf("baseline:%s:%s:latency_%s:%s", namespace, svc, q.name, window)
			baseline := models.Baseline{
				Namespace: namespace,
				Service:   svc,
				Endpoint:  "/",
				Metric:    fmt.Sprintf("latency_%s", q.name),
				Value:     value,
				Window:    window,
				UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			}
			if err := b.store.SetWithTTL(key, baseline, storage.DefaultRetentionTTL); err != nil {
				return fmt.Errorf("failed to store baseline: %w", err)
			}
		}
	}
	return nil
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
