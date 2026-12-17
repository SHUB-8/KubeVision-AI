package tempo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

func testOTLPResponse(service, op string, statusCode string) traceResponse {
	return traceResponse{
		Batches: []spanBatch{{
			Resource: spanResource{
				Attributes: []spanAttr{{Key: "service.name", Value: attrValue{StringValue: service}}},
			},
			ScopeSpans: []scopeSpan{{
				Spans: []rawSpan{{
					SpanID:            "span-1",
					Name:              op,
					StartTimeUnixNano: "1700000000000000000",
					EndTimeUnixNano:   "1700000000010000000",
					Status:            spanStatus{Code: statusCode},
				}},
			}},
		}},
	}
}

func TestSearchTracesBoundsUncachedFetchesAndNegativeStructuralCache(t *testing.T) {
	if traceFetchWorkers < 6 || traceFetchWorkers > 8 {
		t.Fatalf("traceFetchWorkers = %d, expected 6..8", traceFetchWorkers)
	}

	var searchCalls atomic.Int32
	var detailCalls atomic.Int32
	candidates := make([]tempoTrace, 60)
	for i := range candidates {
		id := fmt.Sprintf("trace-rej-%02d", i)
		if i == 59 {
			id = "trace-healthy-ok"
		}
		candidates[i] = tempoTrace{
			TraceID:           id,
			RootServiceName:   "api",
			RootTraceName:     "GET /work",
			StartTimeUnixNano: fmt.Sprintf("%d", 1700000000000000000-int64(i)*1000),
			DurationMs:        10,
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/search":
			searchCalls.Add(1)
			_ = json.NewEncoder(w).Encode(searchResponse{Traces: candidates})
		case strings.HasPrefix(r.URL.Path, "/api/traces/"):
			detailCalls.Add(1)
			id := strings.TrimPrefix(r.URL.Path, "/api/traces/")
			if id == "trace-healthy-ok" {
				_ = json.NewEncoder(w).Encode(testOTLPResponse("api", "GET /work", "STATUS_CODE_OK"))
				return
			}
			// Structural rejection: only system/health span inside trace.
			_ = json.NewEncoder(w).Encode(testOTLPResponse("api", "GET /healthz", "STATUS_CODE_OK"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	// limit=5 -> cap is max(5*2, 40) = 40 uncached GetTrace calls.
	traces, err := c.SearchTraces(context.Background(), "boutique", "", 5, 0, 0, "", "")
	if err != nil {
		t.Fatalf("SearchTraces: %v", err)
	}
	if len(traces) != 0 {
		t.Fatalf("expected 0 traces when all fetched candidates were structurally rejected, got %d", len(traces))
	}
	if got := detailCalls.Load(); got != 40 {
		t.Fatalf("uncached GetTrace calls = %d, want hard cap 40", got)
	}
	// Empty-duration retry must be skipped once the uncached fetch budget is spent.
	if got := searchCalls.Load(); got != 1 {
		t.Fatalf("/api/search calls = %d, want 1 (empty-duration retry skipped when budget spent)", got)
	}

	// Second search: the 40 structurally rejected traces hit negative-verdict cache (skipped),
	// leaving only candidates 40..59 (20 fetches) to reach trace-healthy-ok!
	detailCalls.Store(0)
	traces2, err := c.SearchTraces(context.Background(), "boutique", "", 5, 0, 0, "", "5ms")
	if err != nil {
		t.Fatalf("second SearchTraces: %v", err)
	}
	if len(traces2) != 1 || traces2[0].TraceID != "trace-healthy-ok" {
		t.Fatalf("expected trace-healthy-ok on second pass, got %+v", traces2)
	}
	if got := detailCalls.Load(); got != 20 {
		t.Fatalf("second search GetTrace calls = %d, want 20 (first 40 negatively cached)", got)
	}

	// Third search (warm cache): 0 remote GetTrace calls.
	detailCalls.Store(0)
	traces3, err := c.SearchTraces(context.Background(), "boutique", "", 5, 0, 0, "", "5ms")
	if err != nil {
		t.Fatalf("third SearchTraces: %v", err)
	}
	if len(traces3) != 1 || detailCalls.Load() != 0 {
		t.Fatalf("warm cache search should make 0 GetTrace calls, got %d (traces=%d)", detailCalls.Load(), len(traces3))
	}
}

func TestSearchTracesDoesNotNegativelyCacheStatusMismatch(t *testing.T) {
	var detailCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/search":
			_ = json.NewEncoder(w).Encode(searchResponse{Traces: []tempoTrace{{
				TraceID:           "healthy-trace-1",
				RootServiceName:   "frontend",
				RootTraceName:     "GET /",
				StartTimeUnixNano: "1700000000000000000",
				DurationMs:        15,
			}}})
		case r.URL.Path == "/api/traces/healthy-trace-1":
			detailCalls.Add(1)
			_ = json.NewEncoder(w).Encode(testOTLPResponse("frontend", "GET /", "STATUS_CODE_OK"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	// status=error rejects the healthy trace by status, NOT structural cache.
	errTraces, err := c.SearchTraces(context.Background(), "boutique", "", 10, 0, 0, "error", "5ms")
	if err != nil || len(errTraces) != 0 {
		t.Fatalf("expected empty error results, got %+v err=%v", errTraces, err)
	}

	// Switching to All ("") immediately must return it from traceCache with 0 extra fetches.
	allTraces, err := c.SearchTraces(context.Background(), "boutique", "", 10, 0, 0, "", "5ms")
	if err != nil || len(allTraces) != 1 || allTraces[0].TraceID != "healthy-trace-1" {
		t.Fatalf("expected healthy trace when switching back to All, got %+v err=%v", allTraces, err)
	}
	if detailCalls.Load() != 1 {
		t.Fatalf("expected 1 total GetTrace call across status switch, got %d", detailCalls.Load())
	}
}

func TestSearchTracesRespectsEnrichmentBudgetAndReturnsPartialMatches(t *testing.T) {
	var searchCalls atomic.Int32
	candidates := []tempoTrace{
		{TraceID: "fast-trace", RootServiceName: "frontend", RootTraceName: "GET /", StartTimeUnixNano: "1700000000000000002", DurationMs: 10},
		{TraceID: "slow-trace", RootServiceName: "frontend", RootTraceName: "GET /slow", StartTimeUnixNano: "1700000000000000001", DurationMs: 10},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/search":
			searchCalls.Add(1)
			_ = json.NewEncoder(w).Encode(searchResponse{Traces: candidates})
		case r.URL.Path == "/api/traces/fast-trace":
			_ = json.NewEncoder(w).Encode(testOTLPResponse("frontend", "GET /", "STATUS_CODE_OK"))
		case r.URL.Path == "/api/traces/slow-trace":
			select {
			case <-r.Context().Done():
			case <-time.After(4 * time.Second):
			}
			http.Error(w, "timed out", http.StatusGatewayTimeout)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	start := time.Now()
	traces, err := c.SearchTraces(context.Background(), "boutique", "", 10, 0, 0, "", "")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("SearchTraces: %v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("SearchTraces exceeded enrichment budget: elapsed=%v", elapsed)
	}
	if len(traces) != 1 || traces[0].TraceID != "fast-trace" {
		t.Fatalf("expected partial fast-trace within budget, got %+v", traces)
	}
	if searchCalls.Load() != 1 {
		t.Fatalf("expected 1 /api/search call (fallback skipped after non-empty/budget exit), got %d", searchCalls.Load())
	}
}

func TestGetTraceSingleflightDetachesCallerCancel(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/traces/shared-trace-1" {
			close(started)
			select {
			case <-r.Context().Done():
				http.Error(w, "upstream aborted", http.StatusRequestTimeout)
				return
			case <-time.After(150 * time.Millisecond):
				_ = json.NewEncoder(w).Encode(testOTLPResponse("frontend", "GET /", "STATUS_CODE_OK"))
				return
			}
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	shortCtx, cancelShort := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancelShort()

	errCh := make(chan error, 1)
	go func() {
		_, err := c.GetTrace(shortCtx, "shared-trace-1")
		errCh <- err
	}()

	<-started
	detailCtx, cancelDetail := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelDetail()
	spans, detailErr := c.GetTrace(detailCtx, "shared-trace-1")
	shortErr := <-errCh

	if !errors.Is(shortErr, context.DeadlineExceeded) {
		t.Fatalf("short caller err = %v, want context.DeadlineExceeded", shortErr)
	}
	if detailErr != nil || len(spans) == 0 {
		t.Fatalf("piggybacking detail caller failed when first caller timed out: spans=%d err=%v", len(spans), detailErr)
	}
}

func TestSearchTracesCapsUncachedFetchesAtUpperCeiling(t *testing.T) {
	var detailCalls atomic.Int32
	candidates := make([]tempoTrace, 150)
	for i := range candidates {
		candidates[i] = tempoTrace{
			TraceID:           fmt.Sprintf("trace-cap-%03d", i),
			RootServiceName:   "api",
			RootTraceName:     "GET /work",
			StartTimeUnixNano: fmt.Sprintf("%d", 1700000000000000000-int64(i)*1000),
			DurationMs:        10,
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/search":
			_ = json.NewEncoder(w).Encode(searchResponse{Traces: candidates})
		case strings.HasPrefix(r.URL.Path, "/api/traces/"):
			detailCalls.Add(1)
			_ = json.NewEncoder(w).Encode(testOTLPResponse("api", "GET /healthz", "STATUS_CODE_OK"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	_, err := c.SearchTraces(context.Background(), "boutique", "", 100, 0, 0, "", "5ms")
	if err != nil {
		t.Fatalf("SearchTraces: %v", err)
	}
	if got := detailCalls.Load(); got != maxUncachedFetches {
		t.Fatalf("limit=100 uncached GetTrace calls = %d, want ceiling %d", got, maxUncachedFetches)
	}
}

func TestSearchTracesWithOptionsTargetServiceOperationAndSort(t *testing.T) {
	var seenQ string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			seenQ = r.URL.Query().Get("q")
			_ = json.NewEncoder(w).Encode(searchResponse{
				Traces: []tempoTrace{
					{TraceID: "000000000000000000000000000000a1", RootServiceName: "frontend", RootTraceName: "POST /checkout", StartTimeUnixNano: "1700000000000000000", DurationMs: 25},
					{TraceID: "000000000000000000000000000000b2", RootServiceName: "frontend", RootTraceName: "POST /checkout", StartTimeUnixNano: "1700000001000000000", DurationMs: 180},
				},
			})
		case "/api/traces/000000000000000000000000000000a1":
			_ = json.NewEncoder(w).Encode(traceResponse{
				Batches: []spanBatch{
					{
						Resource: spanResource{Attributes: []spanAttr{{Key: "service.name", Value: attrValue{StringValue: "frontend"}}}},
						ScopeSpans: []scopeSpan{{Spans: []rawSpan{{
							SpanID: "1", Name: "POST /checkout", StartTimeUnixNano: "1700000000000000000", EndTimeUnixNano: "1700000000025000000",
						}}}},
					},
					{
						Resource: spanResource{Attributes: []spanAttr{{Key: "service.name", Value: attrValue{StringValue: "cartservice"}}}},
						ScopeSpans: []scopeSpan{{Spans: []rawSpan{{
							SpanID: "2", ParentSpanID: "1", Name: "GetCart", StartTimeUnixNano: "1700000000005000000", EndTimeUnixNano: "1700000000020000000",
						}}}},
					},
				},
			})
		case "/api/traces/000000000000000000000000000000b2":
			_ = json.NewEncoder(w).Encode(traceResponse{
				Batches: []spanBatch{
					{
						Resource: spanResource{Attributes: []spanAttr{{Key: "service.name", Value: attrValue{StringValue: "frontend"}}}},
						ScopeSpans: []scopeSpan{{Spans: []rawSpan{{
							SpanID: "10", Name: "POST /checkout", StartTimeUnixNano: "1700000001000000000", EndTimeUnixNano: "1700000001180000000",
						}}}},
					},
					{
						Resource: spanResource{Attributes: []spanAttr{{Key: "service.name", Value: attrValue{StringValue: "paymentservice"}}}},
						ScopeSpans: []scopeSpan{{Spans: []rawSpan{{
							SpanID: "11", ParentSpanID: "10", Name: "Charge", StartTimeUnixNano: "1700000001010000000", EndTimeUnixNano: "1700000001160000000",
						}}}},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	traces, err := c.SearchTracesWithOptions(context.Background(), SearchOptions{
		Namespace:     "boutique",
		ServiceName:   "frontend",
		TargetService: "paymentservice",
		Operation:     "Charge",
		Sort:          "duration_desc",
		Limit:         10,
	})
	if err != nil {
		t.Fatalf("SearchTracesWithOptions: %v", err)
	}
	if !strings.Contains(seenQ, `name =~ "(?i).*Charge.*"`) || !strings.Contains(seenQ, `paymentservice`) {
		t.Fatalf("expected TraceQL query to include operation and targetService, got %q", seenQ)
	}
	if len(traces) != 1 || traces[0].TraceID != "000000000000000000000000000000b2" {
		t.Fatalf("expected only paymentservice edge trace b2, got %+v", traces)
	}

	// Verify duration_desc across all traces without targetService filter.
	allSorted, err := c.SearchTracesWithOptions(context.Background(), SearchOptions{
		Namespace:   "boutique",
		ServiceName: "frontend",
		Sort:        "duration_desc",
		Limit:       10,
	})
	if err != nil {
		t.Fatalf("SearchTracesWithOptions sort: %v", err)
	}
	if len(allSorted) != 2 || allSorted[0].DurationMs != 180 || allSorted[1].DurationMs != 25 {
		t.Fatalf("expected duration_desc order [180, 25], got %+v", allSorted)
	}
}

func TestSearchTracesNewestProbesTrailingWindowFirstAndBackfills(t *testing.T) {
	var windows []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/search":
			start := r.URL.Query().Get("start")
			end := r.URL.Query().Get("end")
			windows = append(windows, start+".."+end)
			if start == "1940" && end == "2000" {
				// Return only 1 trace in the trailing 60s slice so backfill triggers for [1700, 1940].
				_ = json.NewEncoder(w).Encode(searchResponse{
					Traces: []tempoTrace{
						{TraceID: "000000000000000000000000000000c1", RootServiceName: "frontend", RootTraceName: "GET /new", StartTimeUnixNano: "1990000000000000000", DurationMs: 10},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(searchResponse{
				Traces: []tempoTrace{
					{TraceID: "000000000000000000000000000000c0", RootServiceName: "frontend", RootTraceName: "GET /old", StartTimeUnixNano: "1800000000000000000", DurationMs: 12},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/api/traces/"):
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "c1") {
				_ = json.NewEncoder(w).Encode(traceResponse{
					Batches: []spanBatch{{
						Resource: spanResource{Attributes: []spanAttr{{Key: "service.name", Value: attrValue{StringValue: "frontend"}}}},
						ScopeSpans: []scopeSpan{{Spans: []rawSpan{{
							TraceID: "000000000000000000000000000000c1", SpanID: "s1", Name: "GET /new",
							StartTimeUnixNano: "1990000000000000000", EndTimeUnixNano: "1990000000010000000",
						}}}},
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(traceResponse{
				Batches: []spanBatch{{
					Resource: spanResource{Attributes: []spanAttr{{Key: "service.name", Value: attrValue{StringValue: "frontend"}}}},
					ScopeSpans: []scopeSpan{{Spans: []rawSpan{{
						TraceID: "000000000000000000000000000000c0", SpanID: "s0", Name: "GET /old",
						StartTimeUnixNano: "1800000000000000000", EndTimeUnixNano: "1800000000012000000",
					}}}},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	traces, err := c.SearchTracesWithOptions(context.Background(), SearchOptions{
		Namespace: "boutique",
		StartSec:  1700,
		EndSec:    2000,
		Limit:     2,
		Sort:      "newest",
	})
	if err != nil {
		t.Fatalf("SearchTracesWithOptions: %v", err)
	}
	if len(windows) != 2 || windows[0] != "1940..2000" || windows[1] != "1700..1940" {
		t.Fatalf("expected trailing probe 1940..2000 then backfill 1700..1940, got %v", windows)
	}
	if len(traces) != 2 || traces[0].TraceID != "000000000000000000000000000000c1" || traces[1].TraceID != "000000000000000000000000000000c0" {
		t.Fatalf("expected newest-first order [c1, c0], got %+v", traces)
	}
}
