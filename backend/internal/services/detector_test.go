package services

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/internal/storage"
	"github.com/kubevision/backend/models"
)

func TestDetectorRedResourceEventsAndLifecycle(t *testing.T) {
	var healthyMode atomic.Bool
	promSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		var results []map[string]any

		switch {
		case strings.Contains(q, "http_server_request_duration_seconds_count") && strings.Contains(q, "5.."):
			if !healthyMode.Load() {
				results = []map[string]any{{
					"metric": map[string]string{"k8s_owner_name": "frontend"},
					"value":  []any{1700000000, "0.08"}, // 8% > 5% critical
				}}
			}
		case strings.Contains(q, "rpc_server_call_duration_seconds_count") && strings.Contains(q, `!="OK"`):
			// adservice server-side clean; error comes from caller-side below
		case strings.Contains(q, "rpc_client_call_duration_seconds_count") && strings.Contains(q, `!="OK"`):
			if !healthyMode.Load() {
				results = []map[string]any{{
					"metric": map[string]string{
						"k8s_owner_name": "frontend",
						"server_address": "adservice",
						"rpc_method":     "hipstershop.AdService/GetAds",
					},
					"value": []any{1700000000, "0.03"}, // 3% warning
				}}
			}
		case strings.Contains(q, "rpc_client_call_duration_seconds_count") && !strings.Contains(q, `!="OK"`):
			results = []map[string]any{{
				"metric": map[string]string{
					"server_address": "adservice",
					"rpc_method":     "hipstershop.AdService/GetAds",
				},
				"value": []any{1700000000, "1.0"},
			}}
		case strings.Contains(q, "http_server_request_duration_seconds_count") || strings.Contains(q, "db_server_operation_duration_seconds_count"):
			results = []map[string]any{
				{"metric": map[string]string{"k8s_owner_name": "frontend"}, "value": []any{1700000000, "5.0"}},
				{"metric": map[string]string{"k8s_owner_name": "adservice"}, "value": []any{1700000000, "2.0"}},
			}
		case strings.Contains(q, "histogram_quantile"):
			// Simulate 10.0s histogram extrapolation peg on server vs fast client-observed latency
			if strings.Contains(q, "db_client_operation_duration_seconds_bucket") {
				results = []map[string]any{{
					"metric": map[string]string{"server_address": "frontend"},
					"value":  []any{1700000000, "0.04"},
				}}
			} else if !healthyMode.Load() && strings.Contains(q, "http_server_request_duration_seconds_bucket") {
				results = []map[string]any{{
					"metric": map[string]string{"k8s_owner_name": "checkoutservice"},
					"value":  []any{1700000000, "0.85"}, // 850ms warning
				}, {
					"metric": map[string]string{"k8s_owner_name": "frontend"},
					"value":  []any{1700000000, "10.0"}, // pegged; client says 40ms -> must be ignored
				}}
			}
		case strings.Contains(q, "container_cpu_usage_seconds_total"):
			if !healthyMode.Load() {
				results = []map[string]any{{
					"metric": map[string]string{"pod": "cartservice-abc123-xyz"},
					"value":  []any{1700000000, "0.48"},
				}}
			}
		case strings.Contains(q, `resource="cpu"`):
			results = []map[string]any{{
				"metric": map[string]string{"pod": "cartservice-abc123-xyz"},
				"value":  []any{1700000000, "0.50"}, // 96% critical
			}}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "vector",
				"result":     results,
			},
		})
	}))
	defer promSrv.Close()

	store, err := storage.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	// Seed one recent Warning event and one stale (>10m) Warning event.
	if err := store.SetWithTTL("event:k8s:boutique:u1", models.KubernetesEvent{
		UID:                "u1",
		Namespace:          "boutique",
		Type:               "Warning",
		Reason:             "Unhealthy",
		Message:            "Readiness probe failed",
		Count:              4,
		InvolvedObjectKind: "Pod",
		InvolvedObjectName: "adservice-74b9bf47c9-kztn7",
		LastObservedAt:     now.Add(-2 * time.Minute).Format(time.RFC3339),
	}, storage.DefaultRetentionTTL); err != nil {
		t.Fatal(err)
	}
	if err := store.SetWithTTL("event:k8s:boutique:stale", models.KubernetesEvent{
		UID:                "stale",
		Namespace:          "boutique",
		Type:               "Warning",
		Reason:             "Unhealthy",
		Message:            "Old probe failure",
		Count:              5,
		InvolvedObjectKind: "Pod",
		InvolvedObjectName: "emailservice-abc-123",
		LastObservedAt:     now.Add(-20 * time.Minute).Format(time.RFC3339),
	}, storage.DefaultRetentionTTL); err != nil {
		t.Fatal(err)
	}

	d := NewDetector(store, nil, prometheus.NewClient(promSrv.URL))
	d.now = func() time.Time { return now }

	thresholds := models.ThresholdSettings{
		ErrorRateWarning:  0.01,
		ErrorRateCritical: 0.05,
		LatencyWarning:    0.5,
		LatencyCritical:   1.0,
		CPUWarning:        0.7,
		CPUCritical:       0.9,
		MemoryWarning:     0.7,
		MemoryCritical:    0.9,
	}

	// Scan 1: expect frontend error_rate (critical), adservice error_rate (warning, client-observed),
	// checkoutservice latency_p95 (warning), cartservice cpu_saturation (critical), adservice probe_unhealthy (critical).
	// frontend latency_p95 (10s peg) and stale emailservice event must NOT fire.
	incidents, err := d.ScanNamespace(context.Background(), "boutique", "5m", thresholds)
	if err != nil {
		t.Fatalf("ScanNamespace 1: %v", err)
	}

	byID := make(map[string]models.Incident, len(incidents))
	for _, inc := range incidents {
		byID[inc.ID] = inc
	}

	if inc, ok := byID["boutique:frontend:error_rate"]; !ok || inc.Severity != "critical" || inc.Status != "active" {
		t.Fatalf("expected critical active frontend error_rate, got %+v (ok=%v)", inc, ok)
	}
	if inc, ok := byID["boutique:adservice:error_rate"]; !ok || inc.Severity != "warning" || inc.Evidence.Source != models.SourceClientObserved || inc.Evidence.CallerService != "frontend" {
		t.Fatalf("expected warning client-observed adservice error_rate from frontend, got %+v (ok=%v)", inc, ok)
	}
	if inc, ok := byID["boutique:checkoutservice:latency_p95"]; !ok || inc.Severity != "warning" {
		t.Fatalf("expected warning checkoutservice latency_p95, got %+v (ok=%v)", inc, ok)
	}
	if inc, ok := byID["boutique:cartservice:cpu_saturation"]; !ok || inc.Severity != "critical" {
		t.Fatalf("expected critical cartservice cpu_saturation, got %+v (ok=%v)", inc, ok)
	}
	if inc, ok := byID["boutique:adservice:probe_unhealthy"]; !ok || inc.Severity != "critical" {
		t.Fatalf("expected critical adservice probe_unhealthy, got %+v (ok=%v)", inc, ok)
	}
	if _, ok := byID["boutique:frontend:latency_p95"]; ok {
		t.Fatalf("10s histogram peg for frontend should have been guarded")
	}
	if _, ok := byID["boutique:emailservice:probe_unhealthy"]; ok {
		t.Fatalf("stale >10m event should not trigger incident")
	}

	// Acknowledge frontend error_rate, then run Scan 2: status must stay acknowledged and occurrences == 2.
	if _, err := d.UpdateIncidentStatus("boutique:frontend:error_rate", "acknowledged"); err != nil {
		t.Fatalf("UpdateIncidentStatus acknowledge: %v", err)
	}
	now = now.Add(30 * time.Second)
	incidents2, err := d.ScanNamespace(context.Background(), "boutique", "5m", thresholds)
	if err != nil {
		t.Fatalf("ScanNamespace 2: %v", err)
	}
	for _, inc := range incidents2 {
		if inc.ID == "boutique:frontend:error_rate" {
			if inc.Status != "acknowledged" || inc.Occurrences != 2 {
				t.Fatalf("expected acknowledged with occurrences=2, got status=%q occ=%d", inc.Status, inc.Occurrences)
			}
		}
	}

	// Scan 3: metrics recover and event ages out -> active/acknowledged RED, resource, and event incidents auto-resolve.
	healthyMode.Store(true)
	now = now.Add(15 * time.Minute)
	incidents3, err := d.ScanNamespace(context.Background(), "boutique", "5m", thresholds)
	if err != nil {
		t.Fatalf("ScanNamespace 3: %v", err)
	}
	for _, inc := range incidents3 {
		if inc.Status != "resolved" {
			t.Errorf("expected %s to auto-resolve, got status=%q", inc.ID, inc.Status)
		}
	}
}

func TestDetectorSuppressesRecoveredStartupProbeEvents(t *testing.T) {
	store, err := storage.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	d := NewDetector(store, nil, nil)
	d.now = func() time.Time { return now }

	// Seed a probe failure 2m ago (within 3m probeLookbackWindow) and another 5m ago (outside 3m).
	for _, ev := range []models.KubernetesEvent{
		{
			UID:                "recent",
			Namespace:          "boutique",
			Type:               "Warning",
			Reason:             "Unhealthy",
			Message:            "Readiness probe failed",
			Count:              2,
			InvolvedObjectKind: "Pod",
			InvolvedObjectName: "redis-cart-0",
			LastObservedAt:     now.Add(-2 * time.Minute).Format(time.RFC3339),
		},
		{
			UID:                "old-startup",
			Namespace:          "boutique",
			Type:               "Warning",
			Reason:             "Unhealthy",
			Message:            "Liveness probe failed",
			Count:              1,
			InvolvedObjectKind: "Pod",
			InvolvedObjectName: "paymentservice-abc-123",
			LastObservedAt:     now.Add(-5 * time.Minute).Format(time.RFC3339),
		},
	} {
		if err := store.SetWithTTL("event:k8s:boutique:"+ev.UID, ev, storage.DefaultRetentionTTL); err != nil {
			t.Fatal(err)
		}
	}

	// Verify podReady suppresses recovered pods: 2m-old event on Ready pod is skipped (>90s grace),
	// 1x event on Ready pod is skipped, and 5m-old event is outside 3m probeLookbackWindow.
	detected := make(map[string]models.Incident)
	podReady := map[string]bool{
		"redis-cart-0": true,
	}
	d.evaluateWarningEvents("boutique", now, map[string]string{"redis-cart-0": "redis-cart"}, podReady, detected, func(inc models.Incident) {
		detected[inc.Service] = inc
	})
	if len(detected) != 0 {
		t.Fatalf("expected recovered/stale probe events to be suppressed, got %+v", detected)
	}

	// If redis-cart-0 is NOT Ready, the 2m-old probe failure MUST still fire and keep LastSeenAt == event timestamp.
	podReady["redis-cart-0"] = false
	d.evaluateWarningEvents("boutique", now, map[string]string{"redis-cart-0": "redis-cart"}, podReady, detected, func(inc models.Incident) {
		detected[inc.Service] = inc
	})
	inc, ok := detected["redis-cart"]
	if !ok {
		t.Fatalf("expected unready pod probe failure to fire")
	}
	if inc.LastSeenAt != now.Add(-2*time.Minute).Format(time.RFC3339) {
		t.Fatalf("expected LastSeenAt to match event LastObservedAt, got %q", inc.LastSeenAt)
	}
}

func TestDetectorFlagsRelativeLatencyRegression(t *testing.T) {
	promSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		var results []map[string]any
		if strings.Contains(q, "http_server_request_duration_seconds_bucket") {
			results = []map[string]any{{
				"metric": map[string]string{"k8s_owner_name": "currencyservice"},
				"value":  []any{1700000000, "0.18"}, // 180ms (< 500ms static threshold, 6x 30ms baseline)
			}}
		} else if strings.Contains(q, "http_server_request_duration_seconds_count") && !strings.Contains(q, "5..") {
			results = []map[string]any{{
				"metric": map[string]string{"k8s_owner_name": "currencyservice"},
				"value":  []any{1700000000, "2.0"},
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

	if err := store.SetWithTTL("baseline:boutique:currencyservice:latency_p95:5m", models.Baseline{
		Namespace: "boutique",
		Service:   "currencyservice",
		Endpoint:  "/",
		Metric:    "latency_p95",
		Value:     0.03, // 30ms
		Window:    "5m",
	}, storage.DefaultRetentionTTL); err != nil {
		t.Fatal(err)
	}

	d := NewDetector(store, nil, prometheus.NewClient(promSrv.URL))
	incidents, err := d.ScanNamespace(context.Background(), "boutique", "5m", models.ThresholdSettings{
		LatencyWarning:  0.5,
		LatencyCritical: 1.0,
	})
	if err != nil {
		t.Fatalf("ScanNamespace: %v", err)
	}
	if len(incidents) != 1 || incidents[0].Rule != "latency_regression" || incidents[0].Severity != "critical" {
		t.Fatalf("expected critical latency_regression, got %+v", incidents)
	}
}
