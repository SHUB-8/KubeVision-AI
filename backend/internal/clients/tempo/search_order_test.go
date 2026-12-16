package tempo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kubevision/backend/models"
)

func traceWithStart(id string, start int64) models.Trace {
	return models.Trace{TraceID: id, Spans: []models.Span{{SpanID: id + "-s", StartTime: start}}}
}

func TestChooseSearchResultPrefersFreshPrimaryEvenWhenShorter(t *testing.T) {
	primary := []models.Trace{traceWithStart("a", 300), traceWithStart("b", 200)}
	fallback := []models.Trace{traceWithStart("c", 100), traceWithStart("d", 90), traceWithStart("e", 80)}
	got, err := chooseSearchResult(primary, nil, fallback, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != len(primary) || got[0].TraceID != "a" {
		t.Fatalf("expected the non-empty primary result, got %+v", got)
	}
}

func TestChooseSearchResultUsesFallbackOnlyWhenPrimaryEmpty(t *testing.T) {
	fallback := []models.Trace{traceWithStart("c", 100)}
	got, err := chooseSearchResult(nil, nil, fallback, nil)
	if err != nil || len(got) != 1 || got[0].TraceID != "c" {
		t.Fatalf("expected fallback, got %+v err=%v", got, err)
	}
	// primary error + empty fallback must surface the primary error
	if _, err := chooseSearchResult(nil, errors.New("boom"), nil, nil); err == nil {
		t.Fatal("expected the primary error to surface")
	}
}

func TestSortTracesByStartDescNewestFirstWithStableTieBreak(t *testing.T) {
	traces := []models.Trace{
		traceWithStart("old", 100),
		traceWithStart("new", 300),
		traceWithStart("mid-b", 200),
		traceWithStart("mid-a", 200),
	}
	sortTracesByStartDesc(traces)
	got := []string{traces[0].TraceID, traces[1].TraceID, traces[2].TraceID, traces[3].TraceID}
	want := []string{"new", "mid-a", "mid-b", "old"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestTraceEarliestSpanStartUsesMinimum(t *testing.T) {
	tr := models.Trace{TraceID: "t", Spans: []models.Span{
		{SpanID: "a", StartTime: 500},
		{SpanID: "b", StartTime: 100},
		{SpanID: "c", StartTime: 300},
	}}
	if got := traceEarliestSpanStart(tr); got != 100 {
		t.Fatalf("earliest = %d, want 100", got)
	}
}

func TestCandidateStartUnixNanoParsesTempoMetadata(t *testing.T) {
	if got := candidateStartUnixNano(tempoTrace{StartTimeUnixNano: "1700000000000000000"}); got != 1700000000000000000 {
		t.Fatalf("start = %d", got)
	}
	if got := candidateStartUnixNano(tempoTrace{StartTimeUnixNano: "garbage"}); got != 0 {
		t.Fatalf("invalid metadata should sort last, got %d", got)
	}
}

func TestSearchTracesScopesByNamespaceInTraceQL(t *testing.T) {
	var seenQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/search" {
			seenQuery = r.URL.Query().Get("q")
			_ = json.NewEncoder(w).Encode(searchResponse{Traces: []tempoTrace{}})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	_, err := c.SearchTraces(context.Background(), "payments", "api", 10, 0, 0, "", "5ms")
	if err != nil {
		t.Fatalf("SearchTraces: %v", err)
	}
	if !strings.Contains(seenQuery, `resource.k8s.namespace.name = "payments"`) {
		t.Fatalf("expected namespace filter in TraceQL query, got %q", seenQuery)
	}
	if !strings.Contains(seenQuery, `span.rpc.method =~ "(?i)(^|.*[./])`) {
		t.Fatalf("expected rpc.method fallback in TraceQL query, got %q", seenQuery)
	}
}

func TestGetTraceChecksHTTPStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "trace not found", http.StatusNotFound)
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	_, err := c.GetTrace(context.Background(), "0123456789abcdef0123456789abcdef")
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("expected HTTP 404 error, got %v", err)
	}
}

func TestSearchTracesErrorFilterAvoidsTautologyAndSkipsUnfilteredFallback(t *testing.T) {
	var queries []string
	var sawTagsFallback bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/search" {
			if q := r.URL.Query().Get("q"); q != "" {
				queries = append(queries, q)
				http.Error(w, "traceql failed", http.StatusInternalServerError)
				return
			}
			if r.URL.Query().Get("tags") != "" {
				sawTagsFallback = true
			}
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	_, err := c.SearchTraces(context.Background(), "boutique", "frontend", 10, 0, 0, "error", "5ms")
	if err == nil {
		t.Fatal("expected error when TraceQL error search fails")
	}
	if sawTagsFallback {
		t.Fatal("status=error search must not fall back to unfiltered tags query")
	}
	if len(queries) == 0 {
		t.Fatal("expected TraceQL query to be sent")
	}
	q := queries[0]
	if strings.Contains(q, `status_code != 0 ||`) {
		t.Fatalf("tautological != 0 || != \"0\" filter still present in %q", q)
	}
	if !strings.Contains(q, `span.rpc.grpc.status_code > 0`) {
		t.Fatalf("expected typed numeric/string gRPC status filter in %q", q)
	}
}

func TestSearchTracesRejectsInvalidMinDuration(t *testing.T) {
	c := NewClient("http://127.0.0.1:0")
	if _, err := c.SearchTraces(context.Background(), "boutique", "frontend", 10, 0, 0, "", "5ms || status = ok"); err == nil {
		t.Fatal("expected invalid minDuration to be rejected")
	}
}

func TestDeriveSpanStatusCodeAndTraceMatchesStatus(t *testing.T) {
	if got := deriveSpanStatusCode("1", map[string]string{"http.status_code": "200"}); got != "STATUS_CODE_OK" {
		t.Fatalf("numeric 1 status = %q, want STATUS_CODE_OK", got)
	}
	if got := deriveSpanStatusCode("STATUS_CODE_OK", map[string]string{
		"http.response.status_code": "200",
		"rpc.grpc.status_code":      "13",
	}); got != "STATUS_CODE_ERROR" {
		t.Fatalf("gRPC error on HTTP 200 = %q, want STATUS_CODE_ERROR", got)
	}
	if !traceMatchesStatus([]models.Span{{StatusCode: "STATUS_CODE_ERROR"}}, "error") {
		t.Fatal("expected traceMatchesStatus error to match")
	}
	if traceMatchesStatus([]models.Span{{StatusCode: "STATUS_CODE_OK"}}, "error") {
		t.Fatal("healthy trace must not match status=error")
	}
	if !traceMatchesStatus([]models.Span{{StatusCode: "STATUS_CODE_UNSET"}}, "unset") {
		t.Fatal("unset trace should match status=unset")
	}
}
