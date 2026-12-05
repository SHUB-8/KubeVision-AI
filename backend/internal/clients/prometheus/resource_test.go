package prometheus

import (
	"encoding/json"
	"math"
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
	curRaw, err := mergeEndpointRPCErrorRatios(json.RawMessage(`[]`), json.RawMessage(`[]`), cliTot, cliErr, "currencyservice", known)
	if err != nil {
		t.Fatalf("mergeEndpointRPCErrorRatios currencyservice error: %v", err)
	}
	for _, entry := range ParseMetricEntries(curRaw) {
		if entry.Metric["rpc_method"] == "hipstershop.PaymentService/Charge" {
			t.Fatalf("currencyservice leaked PaymentService/Charge: %v", entry)
		}
	}

	// paymentservice MUST recover the 0.05/0.15 client error ratio even when server pod has restarted cleanly.
	payRaw, err := mergeEndpointRPCErrorRatios(srvTot, srvErr, cliTot, cliErr, "paymentservice", known)
	if err != nil {
		t.Fatalf("mergeEndpointRPCErrorRatios paymentservice error: %v", err)
	}
	entries := ParseMetricEntries(payRaw)
	if len(entries) != 1 {
		t.Fatalf("expected 1 paymentservice error entry, got %d", len(entries))
	}
	if entries[0].Metric["rpc_method"] != "hipstershop.PaymentService/Charge" {
		t.Fatalf("unexpected method: %v", entries[0].Metric)
	}
	wantRatio := 0.05 / 0.15
	if math.Abs(entries[0].FloatValue()-wantRatio) > 1e-6 {
		t.Fatalf("paymentservice error ratio = %f, want %f", entries[0].FloatValue(), wantRatio)
	}
}
