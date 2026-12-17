package prometheus

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResolveServiceSeriesStepBoundsPoints(t *testing.T) {
	for _, span := range []int64{300, 3600, 86400, 30 * 86400} {
		step := ResolveServiceSeriesStep(1_700_000_000, 1_700_000_000+span)
		if span/step > 120 {
			t.Fatalf("span=%d step=%d produces %d > 120 points", span, step, span/step)
		}
	}
}

func TestWithEvalTimeAppendsTimeParamAndFetchServiceTimeSeries(t *testing.T) {
	var seenEvalTime string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/query" {
			seenEvalTime = r.URL.Query().Get("time")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "vector",
					"result":     []any{},
				},
			})
			return
		}
		q := r.URL.Query().Get("query")
		var res []any
		switch {
		case strings.Contains(q, "5..") || strings.Contains(q, `!="OK"`):
			res = []any{map[string]any{
				"metric": map[string]string{"service_name": "checkout"},
				"values": [][]any{{1000, "0.5"}, {1060, "2.0"}},
			}}
		case strings.Contains(q, "histogram_quantile(0.95"):
			res = []any{map[string]any{
				"metric": map[string]string{"service_name": "checkout"},
				"values": [][]any{{1000, "0.04"}, {1060, "0.25"}},
			}}
		case strings.Contains(q, "histogram_quantile"):
			res = []any{map[string]any{
				"metric": map[string]string{"service_name": "checkout"},
				"values": [][]any{{1000, "0.02"}, {1060, "0.08"}},
			}}
		case strings.Contains(q, "by (le, service_name)"):
			res = []any{
				map[string]any{
					"metric": map[string]string{"service_name": "checkout", "le": "0.01"},
					"values": [][]any{{1000, "5"}, {1060, "4"}},
				},
				map[string]any{
					"metric": map[string]string{"service_name": "checkout", "le": "0.1"},
					"values": [][]any{{1000, "9"}, {1060, "10"}},
				},
				map[string]any{
					"metric": map[string]string{"service_name": "checkout", "le": "+Inf"},
					"values": [][]any{{1000, "10"}, {1060, "10"}},
				},
			}
		default:
			res = []any{map[string]any{
				"metric": map[string]string{"service_name": "checkout"},
				"values": [][]any{{1000, "10"}, {1060, "10"}},
			}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data":   map[string]any{"resultType": "matrix", "result": res},
		})
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	if _, err := c.Query(WithEvalTime(context.Background(), 1700000123), "up"); err != nil {
		t.Fatalf("Query with eval time failed: %v", err)
	}
	if seenEvalTime != "1700000123" {
		t.Fatalf("expected time=1700000123, got %q", seenEvalTime)
	}

	tsData, err := c.FetchServiceTimeSeries(context.Background(), "boutique", "checkout", 1000, 1060, 60)
	if err != nil {
		t.Fatalf("FetchServiceTimeSeries: %v", err)
	}
	if len(tsData.Points) != 2 {
		t.Fatalf("expected 2 points, got %d", len(tsData.Points))
	}
	if tsData.Points[1].Rate != 10 || tsData.Points[1].ErrorRate != 0.2 || tsData.Points[1].LatencyP95 != 0.25 {
		t.Fatalf("unexpected point[1]: %+v", tsData.Points[1])
	}
	if tsData.Heatmap == nil || len(tsData.Heatmap.Buckets) != 3 {
		t.Fatalf("expected 3 heatmap buckets, got %+v", tsData.Heatmap)
	}
	// At ts=1060: le=0.01 is 4, le=0.1 is 10 -> delta=6.
	if tsData.Heatmap.Counts[1][1] != 6 {
		t.Fatalf("expected bucket delta 6 at ts=1060, got %v", tsData.Heatmap.Counts[1][1])
	}
}

func TestFetchServiceTimeSeriesIncludesClientObservedErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		var res []any
		switch {
		case strings.Contains(q, "rpc_client_call_duration_seconds_count") && strings.Contains(q, `!="OK"`):
			res = []any{map[string]any{
				"metric": map[string]string{"server_address": "adservice"},
				"values": [][]any{{1000, "0"}, {1060, "0.02"}},
			}}
		case strings.Contains(q, "rpc_client_call_duration_seconds_count"):
			res = []any{map[string]any{
				"metric": map[string]string{"server_address": "adservice"},
				"values": [][]any{{1000, "2.0"}, {1060, "2.0"}},
			}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data":   map[string]any{"resultType": "matrix", "result": res},
		})
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	tsData, err := c.FetchServiceTimeSeries(context.Background(), "boutique", "adservice", 1000, 1060, 60)
	if err != nil {
		t.Fatalf("FetchServiceTimeSeries: %v", err)
	}
	if len(tsData.Points) != 2 {
		t.Fatalf("expected 2 points, got %d", len(tsData.Points))
	}
	if tsData.Points[1].Rate != 2.0 || tsData.Points[1].ErrorRate != 0.01 {
		t.Fatalf("expected client-observed rate=2.0 errorRate=0.01, got %+v", tsData.Points[1])
	}
}
