package services

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/models"
)

// TestNodeLatencyPrefersServerSideMetrics verifies that when a service node
// has its own server-side latency measured from Prometheus (RED golden signal),
// that server-side latency is preserved, rather than being overwritten by
// an aberrant edge latency.
func TestNodeLatencyPrefersServerSideMetrics(t *testing.T) {
	node := models.Node{ID: "frontend", Label: "frontend", Type: "service"}
	edges := []models.Edge{
		{
			ID:         "e1",
			Source:     "loadgenerator",
			Target:     "frontend",
			Rate:       3.0,
			LatencyP95: 0.020, // 20 ms
		},
		{
			ID:         "e2",
			Source:     "slow-probe",
			Target:     "frontend",
			Rate:       0.01,
			LatencyP95: 10.0, // 10s timeout artifact
		},
	}
	serverLatencies := map[string]float64{
		"frontend": 0.0185, // 18.5 ms measured server-side
	}

	node = AggregateNodeFromEdges(node, edges, serverLatencies)

	if math.Abs(node.LatencyP95-0.0185) > 1e-4 {
		t.Fatalf("expected node latency to equal server-side latency 0.0185s (18.5ms), got %f", node.LatencyP95)
	}
	if node.LatencyP95 >= 1.0 {
		t.Fatalf("node latency was corrupted by 10s edge timeout: got %f", node.LatencyP95)
	}
}

// TestNodeLatencyWeightedFallbackWhenServerMetricsAbsent verifies that when
// server-side latency is missing (e.g. datastore like redis-cart), the node
// calculates traffic-weighted latency instead of taking max(e.LatencyP95).
func TestNodeLatencyWeightedFallbackWhenServerMetricsAbsent(t *testing.T) {
	node := models.Node{ID: "redis-cart", Label: "redis-cart", Type: "service"}
	edges := []models.Edge{
		{
			ID:         "e1",
			Source:     "cartservice",
			Target:     "redis-cart",
			Rate:       100.0,
			LatencyP95: 0.005, // 5 ms at 100 req/s
		},
		{
			ID:         "e2",
			Source:     "stray-scanner",
			Target:     "redis-cart",
			Rate:       0.1,
			LatencyP95: 10.0, // 10s timeout on 0.1 req/s
		},
	}
	serverLatencies := map[string]float64{} // No server metrics

	node = AggregateNodeFromEdges(node, edges, serverLatencies)

	if node.LatencyP95 >= 1.0 {
		t.Fatalf("expected rate-weighted latency (~0.015s), but got unweighted max skew: %f", node.LatencyP95)
	}
	expectedWeighted := (100.0*0.005 + 0.1*10.0) / 100.1
	if math.Abs(node.LatencyP95-expectedWeighted) > 1e-4 {
		t.Fatalf("expected rate-weighted latency %f, got %f", expectedWeighted, node.LatencyP95)
	}
}

// TestNodeLatencyRejects10sArtifactWhenCallersAreFast verifies that when Prometheus
// histogram_quantile pegs at the maximum finite bucket boundary (10.0s) due to
// extrapolation or small sample size, but callers observe normal fast latencies (<5s),
// the node rejects the 10.0s artifact and reports the caller-observed latency.
func TestNodeLatencyRejects10sArtifactWhenCallersAreFast(t *testing.T) {
	node := models.Node{ID: "frontend", Label: "frontend", Type: "service"}
	edges := []models.Edge{
		{
			ID:         "e1",
			Source:     "loadgenerator",
			Target:     "frontend",
			Rate:       1.5,
			LatencyP95: 0.045, // 45ms observed by caller
		},
	}
	serverLatencies := map[string]float64{
		"frontend": 10.0, // Prometheus histogram 10s extrapolation peg
	}

	node = AggregateNodeFromEdges(node, edges, serverLatencies)

	if node.LatencyP95 >= 10.0 {
		t.Fatalf("expected 10.0s artifact to be rejected, but got %f", node.LatencyP95)
	}
	if math.Abs(node.LatencyP95-0.045) > 1e-4 {
		t.Fatalf("expected caller latency 0.045s (45ms), got %f", node.LatencyP95)
	}
}

func TestWeakerSourceProvenanceOrdering(t *testing.T) {
	cases := []struct {
		a, b string
		want string
	}{
		{"", models.SourceClientObserved, models.SourceClientObserved},
		{models.SourceClientObserved, "", models.SourceClientObserved},
		{models.SourceMetrics, models.SourceClientObserved, models.SourceClientObserved},
		{models.SourceClientObserved, models.SourceMetrics, models.SourceClientObserved},
		{models.SourceClientObserved, models.SourceTraces, models.SourceTraces},
		{models.SourceTraces, models.SourceEstimated, models.SourceEstimated},
	}

	for _, tc := range cases {
		if got := weakerSource(tc.a, tc.b); got != tc.want {
			t.Errorf("weakerSource(%q, %q) = %q, want %q", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestDeterministicEdgeIDsAcrossRefreshes(t *testing.T) {
	if got1, got2 := deterministicEdgeID("frontend", "checkoutservice"), deterministicEdgeID("frontend", "checkoutservice"); got1 != got2 || !strings.HasPrefix(got1, "e-") {
		t.Fatalf("expected stable e- prefixed id, got %q and %q", got1, got2)
	}
	if deterministicEdgeID("frontend", "checkoutservice") == deterministicEdgeID("checkoutservice", "frontend") {
		t.Fatalf("expected directional edge IDs to differ")
	}

	promSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		var res []map[string]any
		if strings.Contains(q, "http_client_request_duration_seconds_count") {
			res = []map[string]any{
				{
					"metric": map[string]string{"k8s_owner_name": "frontend", "server_address": "checkoutservice"},
					"value":  []any{1700000000, "2.5"},
				},
				{
					"metric": map[string]string{"k8s_owner_name": "frontend", "server_address": "adservice"},
					"value":  []any{1700000000, "1.5"},
				},
				{
					"metric": map[string]string{"k8s_owner_name": "checkoutservice", "server_address": "paymentservice"},
					"value":  []any{1700000000, "0.5"},
				},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data":   map[string]any{"resultType": "vector", "result": res},
		})
	}))
	defer promSrv.Close()

	svc := NewTopologyService(nil, prometheus.NewClient(promSrv.URL))
	nodeMap := map[string]models.Node{
		"frontend":        {ID: "frontend"},
		"checkoutservice": {ID: "checkoutservice"},
		"adservice":       {ID: "adservice"},
		"paymentservice":  {ID: "paymentservice"},
	}

	var first []models.Edge
	for i := 0; i < 10; i++ {
		edges, _, err := svc.buildEdges(context.Background(), "boutique", "5m", map[string]string{}, map[string]string{}, nodeMap)
		if err != nil {
			t.Fatalf("buildEdges run %d: %v", i, err)
		}
		if len(edges) != 3 {
			t.Fatalf("expected 3 edges, got %d", len(edges))
		}
		if i == 0 {
			first = edges
			continue
		}
		for idx := range edges {
			if edges[idx].ID != first[idx].ID || edges[idx].Source != first[idx].Source || edges[idx].Target != first[idx].Target {
				t.Fatalf("edge drift on run %d index %d: got %+v, want %+v", i, idx, edges[idx], first[idx])
			}
		}
	}
}

func TestProcessFlowsDeduplicatesIntraNamespaceBytes(t *testing.T) {
	b := newEdgeBuilder("boutique", map[string]string{}, map[string]string{}, map[string]models.Node{})
	flow := rawMetricEntry{
		Metric: map[string]string{
			"k8s_src_owner_name": "frontend",
			"k8s_dst_owner_name": "cartservice",
			"k8s_src_namespace":  "boutique",
			"k8s_dst_namespace":  "boutique",
			"direction":          "request",
		},
		Value: []any{1700000000, "1024"},
	}
	b.processFlows([]rawMetricEntry{flow})
	b.processFlows([]rawMetricEntry{flow})
	edges := b.finalizeEdges(map[string]float64{})
	if len(edges) != 1 || edges[0].BytesRate != 1024 {
		t.Fatalf("expected 1 edge with 1024 bytesRate, got %+v", edges)
	}
}

func TestEdgeBuilderPreservesVerbatimRPCAndServerAddresses(t *testing.T) {
	nodeMap := map[string]models.Node{
		"frontend":  {ID: "frontend", Type: "service"},
		"adservice": {ID: "adservice", Type: "service"},
	}
	b := newEdgeBuilder("boutique", map[string]string{}, map[string]string{"adservice": "gRPC"}, nodeMap)
	b.addClientRates([]rawMetricEntry{{
		Metric: map[string]string{
			"service_name":   "frontend",
			"server_address": "adservice",
			"rpc_method":     "/hipstershop.AdService/GetAds",
		},
		Value: []any{1700000000, "2.5"},
	}}, "gRPC", true, b.rpcSeriesRates, func(m map[string]string) string { return m["rpc_method"] })
	edges := b.finalizeEdges(map[string]float64{})
	if len(edges) != 1 {
		t.Fatalf("expected 1 edge, got %+v", edges)
	}
	if len(edges[0].RPCServices) != 1 || edges[0].RPCServices[0] != "hipstershop.AdService" {
		t.Fatalf("expected verbatim rpcServices [hipstershop.AdService], got %+v", edges[0].RPCServices)
	}
	if len(edges[0].ServerAddresses) != 1 || edges[0].ServerAddresses[0] != "adservice" {
		t.Fatalf("expected verbatim serverAddresses [adservice], got %+v", edges[0].ServerAddresses)
	}
}

func TestEdgeBuilderHTTPErrorsDBErrorsAndResidualFlowSplit(t *testing.T) {
	nodeMap := map[string]models.Node{
		"gateway": {ID: "gateway", Type: "service"},
		"orders":  {ID: "orders", Type: "service"},
		"db":      {ID: "db", Type: "service"},
		"batch-a": {ID: "batch-a", Type: "service"},
		"batch-b": {ID: "batch-b", Type: "service"},
	}
	b := newEdgeBuilder("shop", map[string]string{}, map[string]string{
		"orders": "HTTP/1.1",
		"db":     "RESP",
	}, nodeMap)
	httpKey := func(m map[string]string) string { return m["http_route"] }
	b.addClientRates([]rawMetricEntry{{
		Metric: map[string]string{"k8s_owner_name": "gateway", "server_address": "orders", "http_route": "/buy"},
		Value:  []any{1, "4.0"},
	}}, "HTTP/1.1", false, b.httpSeriesRates, httpKey)
	b.addClientRates([]rawMetricEntry{{
		Metric: map[string]string{"k8s_owner_name": "orders", "server_address": "db"},
		Value:  []any{1, "10.0"},
	}}, "", false, b.dbSeriesRates, nil)
	b.applyClientErrors([]rawMetricEntry{{
		Metric: map[string]string{"k8s_owner_name": "gateway", "server_address": "orders", "http_route": "/buy"},
		Value:  []any{1, "0.25"},
	}}, "HTTP/1.1", false, b.httpSeriesRates, httpKey)
	b.applyClientErrors([]rawMetricEntry{{
		Metric: map[string]string{"k8s_owner_name": "orders", "server_address": "db"},
		Value:  []any{1, "0.10"},
	}}, "", false, b.dbSeriesRates, nil)

	// Two unmeasured flows into orders share the residual 6 rps proportionally by bytesRate (1:2 => 2 rps and 4 rps).
	b.processFlows([]rawMetricEntry{
		{Metric: map[string]string{"k8s_src_owner_name": "batch-a", "k8s_dst_owner_name": "orders", "k8s_src_namespace": "shop", "k8s_dst_namespace": "shop", "direction": "request"}, Value: []any{1, "100"}},
		{Metric: map[string]string{"k8s_src_owner_name": "batch-b", "k8s_dst_owner_name": "orders", "k8s_src_namespace": "shop", "k8s_dst_namespace": "shop", "direction": "request"}, Value: []any{1, "200"}},
	})

	edges := b.finalizeEdges(map[string]float64{"orders": 10.0})
	byEdge := map[string]models.Edge{}
	for _, e := range edges {
		byEdge[e.Source+"->"+e.Target] = e
	}
	if byEdge["gateway->orders"].ErrorRate != 0.25 {
		t.Fatalf("expected HTTP edge error 0.25, got %+v", byEdge["gateway->orders"])
	}
	if byEdge["orders->db"].ErrorRate != 0.10 {
		t.Fatalf("expected DB edge error 0.10, got %+v", byEdge["orders->db"])
	}
	if byEdge["batch-a->orders"].Rate != 2.0 || byEdge["batch-b->orders"].Rate != 4.0 {
		t.Fatalf("expected residual split 2.0 / 4.0, got %v / %v", byEdge["batch-a->orders"].Rate, byEdge["batch-b->orders"].Rate)
	}
}
