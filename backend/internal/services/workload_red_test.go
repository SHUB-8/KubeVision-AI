package services

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/kubevision/backend/internal/clients/k8s"
	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/internal/storage"
	"github.com/kubevision/backend/models"
)

type stubK8sInventory struct {
	inv  k8s.NamespaceInventory
	pvcs []models.PVCInfo
}

func (s *stubK8sInventory) GetClusterInfo(context.Context) (*models.ClusterInfo, error) {
	return &models.ClusterInfo{Name: "test", Status: "Ready"}, nil
}
func (s *stubK8sInventory) GetNamespaces(context.Context) ([]string, error) {
	return []string{"boutique"}, nil
}
func (s *stubK8sInventory) GetPods(context.Context, string) ([]models.PodInfo, error) {
	return s.inv.Pods, nil
}
func (s *stubK8sInventory) GetPersistentVolumeClaims(context.Context, string) ([]models.PVCInfo, error) {
	return s.pvcs, nil
}
func (s *stubK8sInventory) GetServicePortProtocols(context.Context, string) (map[string]string, error) {
	return s.inv.ServiceProtocols, nil
}
func (s *stubK8sInventory) GetDeclaredServiceEndpoints(context.Context, string, string) ([]models.Endpoint, error) {
	return nil, nil
}
func (s *stubK8sInventory) GetNamespaceInventory(context.Context, string) (k8s.NamespaceInventory, error) {
	return s.inv, nil
}
func (s *stubK8sInventory) GetDeploymentRollouts(context.Context, string, string) ([]models.DeploymentRollout, error) {
	return nil, nil
}

type stubMetricsReader struct {
	redSnap  prometheus.WorkloadREDSnapshot
	edgeTel  prometheus.EdgeTelemetry
	podRes   prometheus.PodResources
	cluster  prometheus.ClusterResources
	langs    map[string]string
}

func (s *stubMetricsReader) Query(context.Context, string) (json.RawMessage, error) { return nil, nil }
func (s *stubMetricsReader) QueryRange(context.Context, string, int64, int64, int64) (json.RawMessage, error) {
	return nil, nil
}
func (s *stubMetricsReader) FetchWorkloadRED(context.Context, string, string, prometheus.WorkloadREDOptions) (prometheus.WorkloadREDSnapshot, error) {
	return s.redSnap, nil
}
func (s *stubMetricsReader) FetchEdgeTelemetry(context.Context, string, string) (prometheus.EdgeTelemetry, error) {
	return s.edgeTel, nil
}
func (s *stubMetricsReader) FetchEndpointTelemetry(context.Context, string, string, string, map[string]string) (prometheus.EndpointTelemetry, error) {
	return prometheus.EndpointTelemetry{}, nil
}
func (s *stubMetricsReader) FetchNamespaceEndpointMetrics(context.Context, string, string) (prometheus.NamespaceEndpointTelemetry, error) {
	return prometheus.NamespaceEndpointTelemetry{}, nil
}
func (s *stubMetricsReader) FetchServiceTimeSeries(context.Context, string, string, int64, int64, int64) (prometheus.ServiceTimeSeriesData, error) {
	return prometheus.ServiceTimeSeriesData{}, nil
}
func (s *stubMetricsReader) FetchPodResources(context.Context, string) (prometheus.PodResources, error) {
	return s.podRes, nil
}
func (s *stubMetricsReader) FetchClusterResources(context.Context) (prometheus.ClusterResources, error) {
	return s.cluster, nil
}
func (s *stubMetricsReader) GetServiceLanguages(context.Context, string) (map[string]string, error) {
	return s.langs, nil
}

func TestAggregateWorkloadREDPegGuardAndFallback(t *testing.T) {
	snap := prometheus.WorkloadREDSnapshot{
		ServerRates: []prometheus.VectorResult{
			{Metric: map[string]string{"k8s_owner_name": "frontend"}, Value: []any{1, "10.0"}},
			{Metric: map[string]string{"k8s_owner_name": "redis-cart"}, Value: []any{1, "5.0"}},
		},
		HTTPServerErrors: []prometheus.VectorResult{
			{Metric: map[string]string{"k8s_owner_name": "frontend"}, Value: []any{1, "0.02"}},
		},
		ClientServerErrors: []prometheus.VectorResult{
			{Metric: map[string]string{"server_address": "redis-cart"}, Value: []any{1, "0.04"}},
		},
		Latencies: map[string]prometheus.LatencyQuantileSeries{
			"0.95": {
				HTTPServer: []prometheus.VectorResult{
					{Metric: map[string]string{"k8s_owner_name": "frontend"}, Value: []any{1, "10.0"}},
				},
				Client: []prometheus.VectorResult{
					{Metric: map[string]string{"server_address": "frontend"}, Value: []any{1, "0.03"}},
					{Metric: map[string]string{"server_address": "redis-cart"}, Value: []any{1, "0.004"}},
				},
			},
		},
	}

	got := AggregateWorkloadRED(snap)
	if got["frontend"].Latency("0.95").Value != 0.03 || got["frontend"].Latency("0.95").Source != models.SourceClientObserved {
		t.Fatalf("frontend pegged server latency should fall back to fast client latency, got %+v", got["frontend"].Latency("0.95"))
	}
	if got["redis-cart"].ErrorRate != 0.04 || got["redis-cart"].ErrorRateSource != models.SourceClientObserved {
		t.Fatalf("redis-cart should inherit client-observed error rate, got %+v", got["redis-cart"])
	}
}

func TestTopologyAndDetectorWorkOverSubstitutableSeams(t *testing.T) {
	k8sStub := &stubK8sInventory{
		inv: k8s.NamespaceInventory{
			Pods: []models.PodInfo{
				{Name: "frontend-0", WorkloadName: "frontend", Status: "Running", Ready: true, IP: "10.0.0.1"},
				{Name: "cart-0", WorkloadName: "cartservice", Status: "Running", Ready: false, WaitingReason: "CrashLoopBackOff", Restart: 3, IP: "10.0.0.2"},
			},
			ServiceProtocols: map[string]string{"frontend": "HTTP/1.1", "cartservice": "gRPC"},
			IPToService:      map[string]string{"10.0.0.1": "frontend", "10.0.0.2": "cartservice"},
		},
	}
	promStub := &stubMetricsReader{
		edgeTel: prometheus.EdgeTelemetry{
			HTTPClientRates: []prometheus.VectorResult{
				{Metric: map[string]string{"k8s_owner_name": "frontend", "server_address": "cartservice"}, Value: []any{1, "4.0"}},
			},
		},
		redSnap: prometheus.WorkloadREDSnapshot{ErrorsOK: true, LatencyOK: true},
		podRes:  prometheus.PodResources{OK: true},
	}

	topoSvc := NewTopologyService(k8sStub, promStub)
	topo, err := topoSvc.GetTopology(context.Background(), "boutique", "5m")
	if err != nil {
		t.Fatalf("GetTopology: %v", err)
	}
	if len(topo.Nodes) != 2 || len(topo.Edges) != 1 || topo.Edges[0].Rate != 4.0 {
		t.Fatalf("unexpected topology over stub seams: %+v", topo)
	}

	store := storage.NewMemoryStore()
	det := NewDetector(store, k8sStub, promStub)
	det.now = func() time.Time { return time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC) }
	incidents, err := det.ScanNamespace(context.Background(), "boutique", "5m", models.ThresholdSettings{})
	if err != nil {
		t.Fatalf("ScanNamespace: %v", err)
	}
	if len(incidents) != 1 || incidents[0].Rule != "pod_crash" || incidents[0].Service != "cartservice" {
		t.Fatalf("expected pod_crash incident for cartservice, got %+v", incidents)
	}
}

func TestAggregateWorkloadREDDeduplicatesAndWeightsErrorRate(t *testing.T) {
	snap := prometheus.WorkloadREDSnapshot{
		ServerRates: []prometheus.VectorResult{
			{Metric: map[string]string{"k8s_owner_name": "api"}, Value: []any{1, "101.0"}},
			{Metric: map[string]string{"service_name": "api"}, Value: []any{1, "101.0"}},
		},
		HTTPServerRates: []prometheus.VectorResult{
			{Metric: map[string]string{"service_name": "api"}, Value: []any{1, "100.0"}},
		},
		RPCServerRates: []prometheus.VectorResult{
			{Metric: map[string]string{"service_name": "api"}, Value: []any{1, "1.0"}},
		},
		HTTPServerErrors: []prometheus.VectorResult{
			{Metric: map[string]string{"service_name": "api"}, Value: []any{1, "0.0"}},
		},
		RPCServerErrors: []prometheus.VectorResult{
			{Metric: map[string]string{"service_name": "api"}, Value: []any{1, "1.0"}},
			{Metric: map[string]string{"k8s_owner_name": "api"}, Value: []any{1, "1.0"}},
		},
	}

	got := AggregateWorkloadRED(snap)
	w := got["api"]
	if w.Rate != 101.0 {
		t.Fatalf("api Rate = %v, want 101.0 (no double-counting)", w.Rate)
	}
	wantErr := 1.0 / 101.0
	if w.ErrorRate < wantErr-1e-6 || w.ErrorRate > wantErr+1e-6 {
		t.Fatalf("api ErrorRate = %v, want volume-weighted %v", w.ErrorRate, wantErr)
	}
}

func TestAggregateWorkloadREDDualProtocolOmittedZeroErrorAndMaxLatency(t *testing.T) {
	snap := prometheus.WorkloadREDSnapshot{
		ServerRates: []prometheus.VectorResult{
			{Metric: map[string]string{"k8s_owner_name": "gateway"}, Value: []any{1, "10.0"}},
		},
		HTTPServerRates: []prometheus.VectorResult{
			{Metric: map[string]string{"k8s_owner_name": "gateway"}, Value: []any{1, "8.0"}},
		},
		RPCServerRates: []prometheus.VectorResult{
			{Metric: map[string]string{"k8s_owner_name": "gateway"}, Value: []any{1, "2.0"}},
		},
		// Healthy HTTP emits no error series; RPC reports 50% errors.
		RPCServerErrors: []prometheus.VectorResult{
			{Metric: map[string]string{"k8s_owner_name": "gateway"}, Value: []any{1, "0.5"}},
		},
		// HTTP reports NaN (should be ignored rather than zeroing out RPC errors).
		HTTPServerErrors: []prometheus.VectorResult{
			{Metric: map[string]string{"k8s_owner_name": "gateway"}, Value: []any{1, "NaN"}},
		},
		Latencies: map[string]prometheus.LatencyQuantileSeries{
			"0.95": {
				HTTPServer: []prometheus.VectorResult{
					{Metric: map[string]string{"k8s_owner_name": "gateway"}, Value: []any{1, "0.02"}},
				},
				RPCServer: []prometheus.VectorResult{
					{Metric: map[string]string{"k8s_owner_name": "gateway"}, Value: []any{1, "0.35"}},
				},
			},
		},
	}

	got := AggregateWorkloadRED(snap)["gateway"]
	if got.ErrorRate < 0.099 || got.ErrorRate > 0.101 {
		t.Fatalf("gateway ErrorRate = %v, want 0.10 across 8 HTTP + 2 RPC rps", got.ErrorRate)
	}
	if got.Latency("0.95").Value != 0.35 {
		t.Fatalf("gateway p95 = %v, want max non-pegged 0.35", got.Latency("0.95").Value)
	}
}
