package services

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/internal/storage"
	"github.com/kubevision/backend/models"
)

func TestBaselinerNamespacesAreIsolated(t *testing.T) {
	promSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		val := "1.0"
		if containsSubstr(q, `k8s_namespace_name="app-b"`) {
			val = "9.5"
		}
		if containsSubstr(q, "histogram_quantile") {
			if containsSubstr(q, `k8s_namespace_name="app-b"`) {
				val = "0.25"
			} else {
				val = "0.02"
			}
		}
		resp := map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "vector",
				"result": []map[string]any{
					{
						"metric": map[string]string{
							"k8s_owner_name": "api",
							"server_address": "api",
						},
						"value": []any{1700000000, val},
					},
				},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer promSrv.Close()

	store, err := storage.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	b := NewBaseliner(store, prometheus.NewClient(promSrv.URL))
	if err := b.CalculateBaselines(context.Background(), "app-a", "5m"); err != nil {
		t.Fatalf("CalculateBaselines app-a: %v", err)
	}
	if err := b.CalculateBaselines(context.Background(), "app-b", "5m"); err != nil {
		t.Fatalf("CalculateBaselines app-b: %v", err)
	}

	gotA, err := b.GetBaselines("app-a", "api", "5m")
	if err != nil {
		t.Fatalf("GetBaselines app-a: %v", err)
	}
	gotB, err := b.GetBaselines("app-b", "api", "5m")
	if err != nil {
		t.Fatalf("GetBaselines app-b: %v", err)
	}
	if len(gotA) == 0 || len(gotB) == 0 {
		t.Fatalf("expected baselines for both namespaces, got lenA=%d lenB=%d", len(gotA), len(gotB))
	}

	var rateA, rateB float64
	for _, bl := range gotA {
		if bl.Namespace != "app-a" {
			t.Errorf("app-a baseline had namespace %q", bl.Namespace)
		}
		if bl.Metric == "rate" {
			rateA = bl.Value
		}
	}
	for _, bl := range gotB {
		if bl.Namespace != "app-b" {
			t.Errorf("app-b baseline had namespace %q", bl.Namespace)
		}
		if bl.Metric == "rate" {
			rateB = bl.Value
		}
	}
	if rateA != 1.0 || rateB != 9.5 {
		t.Errorf("expected isolated rates (1.0, 9.5), got (%v, %v)", rateA, rateB)
	}

	empty, err := b.GetBaselines("app-c", "api", "5m")
	if err != nil {
		t.Fatalf("GetBaselines empty: %v", err)
	}
	if empty == nil {
		t.Errorf("expected non-nil empty slice when no baselines exist")
	}
}

func TestBaselinerRecordsEndpointAndErrorRateBaselines(t *testing.T) {
	promSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		var results []map[string]any
		switch {
		case containsSubstr(q, "http_route") && containsSubstr(q, `5..`):
			results = []map[string]any{{
				"metric": map[string]string{
					"k8s_owner_name":      "frontend",
					"http_route":          "/product/*",
					"http_request_method": "GET",
				},
				"value": []any{1700000000, "0.02"},
			}}
		case containsSubstr(q, "http_route") && containsSubstr(q, "histogram_quantile"):
			results = []map[string]any{{
				"metric": map[string]string{
					"k8s_owner_name":      "frontend",
					"http_route":          "/product/*",
					"http_request_method": "GET",
				},
				"value": []any{1700000000, "0.045"},
			}}
		case containsSubstr(q, "http_route"):
			results = []map[string]any{{
				"metric": map[string]string{
					"k8s_owner_name":      "frontend",
					"http_route":          "/product/*",
					"http_request_method": "GET",
				},
				"value": []any{1700000000, "3.2"},
			}}
		case containsSubstr(q, "rpc_method") && containsSubstr(q, "histogram_quantile"):
			results = []map[string]any{{
				"metric": map[string]string{
					"k8s_owner_name": "adservice",
					"rpc_method":     "hipstershop.AdService/GetAds",
				},
				"value": []any{1700000000, "0.012"},
			}}
		default:
			results = []map[string]any{{
				"metric": map[string]string{
					"k8s_owner_name": "frontend",
				},
				"value": []any{1700000000, "3.2"},
			}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data":   map[string]any{"resultType": "vector", "result": results},
		})
	}))
	defer promSrv.Close()

	store, err := storage.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	b := NewBaseliner(store, prometheus.NewClient(promSrv.URL))
	if err := b.CalculateBaselines(context.Background(), "boutique", "5m"); err != nil {
		t.Fatalf("CalculateBaselines: %v", err)
	}

	gotFrontend, err := b.GetBaselines("boutique", "frontend", "5m")
	if err != nil {
		t.Fatalf("GetBaselines frontend: %v", err)
	}
	foundSvcErr := false
	foundEpLat := false
	foundEpErr := false
	for _, bl := range gotFrontend {
		if bl.Endpoint == "/" && bl.Metric == "error_rate" {
			foundSvcErr = true
		}
		if bl.Endpoint == "GET /product/*" && bl.Metric == "latency_p95" && bl.Value == 0.045 {
			foundEpLat = true
		}
		if bl.Endpoint == "GET /product/*" && bl.Metric == "error_rate" && bl.Value == 0.02 {
			foundEpErr = true
		}
	}
	if !foundSvcErr || !foundEpLat || !foundEpErr {
		t.Fatalf("missing expected baselines: svcErr=%v epLat=%v epErr=%v (got=%+v)", foundSvcErr, foundEpLat, foundEpErr, gotFrontend)
	}
}

func TestBaselinerNilPromClientDoesNotPanic(t *testing.T) {
	store := storage.NewMemoryStore()
	defer store.Close()

	b := NewBaseliner(store, nil)
	if err := b.CalculateBaselines(context.Background(), "boutique", "5m"); err != nil {
		t.Fatalf("expected nil error when promClient is nil, got %v", err)
	}
}

func TestBaselinerFreezesServicesWithActiveRedIncidents(t *testing.T) {
	promSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		val := "0.50" // elevated 500ms latency
		if !containsSubstr(q, "histogram_quantile") {
			val = "5.0"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "vector",
				"result": []map[string]any{{
					"metric": map[string]string{"service_name": "checkout"},
					"value":  []any{1700000000, val},
				}},
			},
		})
	}))
	defer promSrv.Close()

	store := storage.NewMemoryStore()
	defer store.Close()
	if err := store.SaveBaselinesBatch([]models.Baseline{{
		Namespace: "boutique", Service: "checkout", Endpoint: "/", Metric: "latency_p95", Value: 0.05, Window: "5m",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIncident(models.Incident{
		ID: "boutique:checkout:latency_regression", Namespace: "boutique", Service: "checkout",
		Rule: "latency_regression", Category: "red", Status: "active", Severity: "critical",
	}); err != nil {
		t.Fatal(err)
	}

	b := NewBaseliner(store, prometheus.NewClient(promSrv.URL))
	if err := b.CalculateBaselines(context.Background(), "boutique", "5m"); err != nil {
		t.Fatalf("CalculateBaselines: %v", err)
	}
	got, err := store.GetBaselineValue("boutique", "checkout", "latency_p95", "5m")
	if err != nil {
		t.Fatal(err)
	}
	if got != 0.05 {
		t.Fatalf("expected baseline frozen at 0.05 during active incident, got %v", got)
	}
}

func TestBaselinerSmoothsZeroBaselineAndSkipsIdleErrorDecay(t *testing.T) {
	store := storage.NewMemoryStore()
	defer store.Close()

	// Seed healthy zero error baseline for api and existing 0.12 baseline for idle.
	_ = store.SaveBaselinesBatch([]models.Baseline{
		{Namespace: "boutique", Service: "api", Endpoint: "/", Metric: "error_rate", Window: "5m", Value: 0.0},
		{Namespace: "boutique", Service: "idle", Endpoint: "/", Metric: "error_rate", Window: "5m", Value: 0.12},
	})

	promStub := &stubMetricsReader{
		redSnap: prometheus.WorkloadREDSnapshot{
			RatesOK:  true,
			ErrorsOK: true,
			ServerRates: []prometheus.VectorResult{
				{Metric: map[string]string{"k8s_owner_name": "api"}, Value: []any{1, "10.0"}},
				{Metric: map[string]string{"k8s_owner_name": "idle"}, Value: []any{1, "0.0"}},
			},
			HTTPServerRates: []prometheus.VectorResult{
				{Metric: map[string]string{"k8s_owner_name": "api"}, Value: []any{1, "10.0"}},
			},
			HTTPServerErrors: []prometheus.VectorResult{
				{Metric: map[string]string{"k8s_owner_name": "api"}, Value: []any{1, "0.5"}},
				{Metric: map[string]string{"k8s_owner_name": "idle"}, Value: []any{1, "NaN"}},
			},
		},
	}

	b := NewBaseliner(store, promStub)
	if err := b.CalculateBaselines(context.Background(), "boutique", "5m"); err != nil {
		t.Fatalf("CalculateBaselines: %v", err)
	}

	apiErr, err := store.GetBaselineValue("boutique", "api", "error_rate", "5m")
	if err != nil {
		t.Fatal(err)
	}
	// EWMA(0.2) of 0.5 against prior 0.0 = 0.10 (not raw 0.5).
	if apiErr < 0.099 || apiErr > 0.101 {
		t.Fatalf("expected api error baseline smoothed to 0.10, got %v", apiErr)
	}

	idleErr, err := store.GetBaselineValue("boutique", "idle", "error_rate", "5m")
	if err != nil {
		t.Fatal(err)
	}
	// Idle service with NaN/0 traffic must keep its prior 0.12 baseline intact.
	if idleErr != 0.12 {
		t.Fatalf("expected idle error baseline preserved at 0.12, got %v", idleErr)
	}
}

func containsSubstr(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexSubstr(s, sub) >= 0)
}

func indexSubstr(s, sub string) int {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
