package services

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/internal/storage"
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
