package prometheus

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExtractPodName(t *testing.T) {
	tests := []struct {
		metric   map[string]string
		expected string
	}{
		{map[string]string{"pod": "frontend-123"}, "frontend-123"},
		{map[string]string{"k8s_pod_name": "cartservice-456"}, "cartservice-456"},
		{map[string]string{"pod": "priority-pod", "k8s_pod_name": "other-pod"}, "priority-pod"},
		{map[string]string{"container": "app"}, ""},
	}

	for _, tc := range tests {
		got := ExtractPodName(tc.metric)
		if got != tc.expected {
			t.Errorf("ExtractPodName(%v) = %q, want %q", tc.metric, got, tc.expected)
		}
	}
}

func TestResolveRPCTarget(t *testing.T) {
	known := BuildServiceLookup("paymentservice", "recommendationservice", "currencyservice", "cart-service")
	tests := []struct {
		serverAddr string
		rpcMethod  string
		want       string
	}{
		{"currencyservice", "hipstershop.PaymentService/Charge", "paymentservice"},
		{"cartservice", "hipstershop.RecommendationService/ListRecommendations", "recommendationservice"},
		{"currencyservice", "/hipstershop.CartService/GetCart", "cart-service"},
		{"cartservice", "_OTHER", "cartservice"},
		{"cartservice", "external.v1.BillingService/Pay", "cartservice"},
		{"paymentservice", "hipstershop.PaymentService/Charge", "paymentservice"},
	}

	for _, tc := range tests {
		if got := ResolveRPCTarget(tc.serverAddr, tc.rpcMethod, known); got != tc.want {
			t.Errorf("ResolveRPCTarget(%q, %q) = %q, want %q", tc.serverAddr, tc.rpcMethod, got, tc.want)
		}
	}
}

func TestMergeEndpointRPCErrorRatiosAndSeries(t *testing.T) {
	known := BuildServiceLookup("currencyservice", "paymentservice")

	// Simulate post-recovery state: paymentservice server sees 0.1/s healthy calls,
	// while caller metrics recorded 0.05/s errors misattributed under currencyservice.
	srvTot := json.RawMessage(`[{"metric":{"rpc_method":"hipstershop.PaymentService/Charge"},"value":[1,"0.1"]}]`)
	srvErr := json.RawMessage(`[]`)
	cliTot := json.RawMessage(`[
		{"metric":{"rpc_method":"hipstershop.PaymentService/Charge","server_address":"currencyservice"},"value":[1,"0.15"]},
		{"metric":{"rpc_method":"hipstershop.CurrencyService/Convert","server_address":"currencyservice"},"value":[1,"0.5"]}
	]`)
	cliErr := json.RawMessage(`[
		{"metric":{"rpc_method":"hipstershop.PaymentService/Charge","server_address":"currencyservice"},"value":[1,"0.05"]}
	]`)

	// currencyservice must NOT inherit PaymentService/Charge errors.
	curRatios := mergeEndpointRPCErrorRatios(json.RawMessage(`[]`), json.RawMessage(`[]`), cliTot, cliErr, "currencyservice", known)
	if _, leaked := curRatios["hipstershop.PaymentService/Charge"]; leaked {
		t.Fatalf("currencyservice leaked PaymentService/Charge: %v", curRatios)
	}

	// paymentservice MUST recover the 0.05/0.15 client error ratio even when server pod has restarted cleanly.
	payRatios := mergeEndpointRPCErrorRatios(srvTot, srvErr, cliTot, cliErr, "paymentservice", known)
	if len(payRatios) != 1 {
		t.Fatalf("expected 1 paymentservice error entry, got %d: %v", len(payRatios), payRatios)
	}
	gotRatio, ok := payRatios["hipstershop.PaymentService/Charge"]
	if !ok {
		t.Fatalf("missing PaymentService/Charge ratio: %v", payRatios)
	}
	wantRatio := 0.05 / 0.15
	if math.Abs(gotRatio-wantRatio) > 1e-6 {
		t.Fatalf("paymentservice error ratio = %f, want %f", gotRatio, wantRatio)
	}
}

func TestFetchClusterResourcesAndStrictErrorsOK(t *testing.T) {
	var seenCPUQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		if strings.Contains(q, "node_cpu_seconds_total") && strings.Contains(q, "count(") {
			seenCPUQuery = q
		}
		if strings.Contains(q, "http_server_request_duration_seconds_count") && strings.Contains(q, "5..") {
			http.Error(w, "prom partial failure", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data":   map[string]any{"resultType": "vector", "result": []any{}},
		})
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	if _, err := c.FetchClusterResources(context.Background()); err != nil {
		t.Fatalf("FetchClusterResources: %v", err)
	}
	if !strings.Contains(seenCPUQuery, "count by (instance, cpu)") {
		t.Fatalf("expected per-instance CPU count query, got %q", seenCPUQuery)
	}

	snap, err := c.FetchWorkloadRED(context.Background(), "boutique", "5m", WorkloadREDOptions{})
	if err != nil {
		t.Fatalf("FetchWorkloadRED unexpected rate error: %v", err)
	}
	if !snap.RatesOK {
		t.Fatal("expected RatesOK to be true")
	}
	if snap.ErrorsOK {
		t.Fatal("expected ErrorsOK to be false when HTTP error query failed")
	}
}
