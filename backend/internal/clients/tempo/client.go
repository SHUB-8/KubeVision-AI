package tempo

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kubevision/backend/internal/cache"
	"github.com/kubevision/backend/internal/clients/httpclient"
	"github.com/kubevision/backend/models"
)

// TraceReader defines the Tempo trace-store seam consumed by handlers and services.
type TraceReader interface {
	Health(ctx context.Context) error
	SearchTraces(ctx context.Context, namespace, serviceName string, limit int, startSec, endSec int64, status, minDuration string) ([]models.Trace, error)
	SearchTracesWithOptions(ctx context.Context, opts SearchOptions) ([]models.Trace, error)
	GetTrace(ctx context.Context, traceID string) ([]models.Span, error)
	SampleRootTraces(ctx context.Context, maxRoots int) ([][]models.Span, error)
}

// SearchOptions configures TraceQL querying, bounded enrichment, and result sorting.
type SearchOptions struct {
	Namespace     string
	ServiceName   string
	TargetService string
	Operation     string
	Sort          string
	Limit         int
	StartSec      int64
	EndSec        int64
	Status        string
	MinDuration   string
}

type Client struct {
	baseURL       string
	client        *http.Client
	traceCache    *cache.TTLSingleflight[[]models.Span]
	rejectedCache *cache.TTLSingleflight[struct{}]
}

const (
	traceFetchWorkers       = 8
	traceCacheTTL           = 45 * time.Second
	maxTraceCacheEntries    = 256
	maxParentlessSpans      = 12
	minSearchDuration       = "2ms"
	traceSearchOversample   = 6
	minSearchCandidates     = 120
	maxUncachedFetches      = 80
	traceEnrichBudget       = 2 * time.Second
	singleTraceFetchTimeout = 10 * time.Second
)

var bareHTTPMethod = regexp.MustCompile(`^[A-Z]{3,7}$`)

type searchResponse struct {
	Traces []tempoTrace `json:"traces"`
}

type tempoTrace struct {
	TraceID           string `json:"traceID"`
	RootServiceName   string `json:"rootServiceName"`
	RootTraceName     string `json:"rootTraceName"`
	StartTimeUnixNano string `json:"startTimeUnixNano"`
	DurationMs        int64  `json:"durationMs"`
}

type traceResponse struct {
	Batches []spanBatch `json:"batches"`
}

type spanBatch struct {
	Resource   spanResource `json:"resource"`
	ScopeSpans []scopeSpan  `json:"scopeSpans"`
}

type spanResource struct {
	Attributes []spanAttr `json:"attributes"`
}

type scopeSpan struct {
	Spans []rawSpan `json:"spans"`
}

type rawSpan struct {
	TraceID           string     `json:"traceId"`
	SpanID            string     `json:"spanId"`
	ParentSpanID      string     `json:"parentSpanId"`
	Name              string     `json:"name"`
	StartTimeUnixNano string     `json:"startTimeUnixNano"`
	EndTimeUnixNano   string     `json:"endTimeUnixNano"`
	Kind              string     `json:"kind"`
	Status            spanStatus `json:"status"`
	Attributes        []spanAttr `json:"attributes"`
}

type spanStatus struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type spanAttr struct {
	Key   string    `json:"key"`
	Value attrValue `json:"value"`
}

type attrValue struct {
	StringValue string   `json:"stringValue"`
	IntValue    any      `json:"intValue"`
	BoolValue   *bool    `json:"boolValue"`
	DoubleValue *float64 `json:"doubleValue"`
}

func (v attrValue) String() string {
	if v.StringValue != "" {
		return v.StringValue
	}
	if v.IntValue != nil {
		return fmt.Sprintf("%v", v.IntValue)
	}
	if v.BoolValue != nil {
		return fmt.Sprintf("%t", *v.BoolValue)
	}
	if v.DoubleValue != nil {
		return fmt.Sprintf("%v", *v.DoubleValue)
	}
	return ""
}

func newTraceCache() *cache.TTLSingleflight[[]models.Span] {
	return cache.NewTTLSingleflight[[]models.Span](cache.Options[[]models.Span]{
		MaxEntries:      maxTraceCacheEntries,
		DetachedTimeout: singleTraceFetchTimeout,
		Clone:           cloneSpans,
	})
}

func newRejectedCache() *cache.TTLSingleflight[struct{}] {
	return cache.NewTTLSingleflight[struct{}](cache.Options[struct{}]{
		MaxEntries: maxTraceCacheEntries,
	})
}

func NewClient(baseURL string) *Client {
	return &Client{
		baseURL:       baseURL,
		client:        httpclient.NewDefaultClient(),
		traceCache:    newTraceCache(),
		rejectedCache: newRejectedCache(),
	}
}

func isSystemOrHealthOperation(name string) bool {
	if name == "" {
		return false
	}
	lower := strings.ToLower(name)
	return strings.Contains(lower, "health") ||
		strings.Contains(lower, "healthz") ||
		strings.Contains(lower, "_healthz") ||
		strings.Contains(lower, "liveness") ||
		strings.Contains(lower, "readiness") ||
		strings.Contains(lower, "traceservice/export") ||
		strings.Contains(lower, "opentelemetry.proto")
}

func isSystemOrHealthSpan(s models.Span) bool {
	if isSystemOrHealthOperation(s.OperationName) {
		return true
	}
	path := strings.ToLower(s.Attributes["url.path"])
	if strings.Contains(path, "health") || strings.Contains(path, "_healthz") {
		return true
	}
	target := strings.ToLower(s.Attributes["http.target"])
	if strings.Contains(target, "health") || strings.Contains(target, "_healthz") {
		return true
	}
	ua := strings.ToLower(s.Attributes["user_agent.original"])
	return strings.Contains(ua, "kube-probe")
}

func (c *Client) executeSearch(ctx context.Context, params url.Values) (*searchResponse, error) {
	u := fmt.Sprintf("%s/api/search?%s", c.baseURL, params.Encode())
	searchResp, err := httpclient.GetJSON[searchResponse](ctx, c.client, u, "tempo search")
	if err != nil {
		return nil, err
	}
	return &searchResp, nil
}

func filterAndSortCandidates(raw []tempoTrace) []tempoTrace {
	return filterAndSortCandidatesForMode(raw, "")
}

func filterAndSortCandidatesForMode(raw []tempoTrace, sortMode string) []tempoTrace {
	candidates := make([]tempoTrace, 0, len(raw))
	for _, t := range raw {
		if !isSystemOrHealthOperation(t.RootTraceName) {
			candidates = append(candidates, t)
		}
	}
	slices.SortStableFunc(candidates, func(a, b tempoTrace) int {
		switch sortMode {
		case "oldest":
			if c := cmp.Compare(candidateStartUnixNano(a), candidateStartUnixNano(b)); c != 0 {
				return c
			}
		case "duration_desc":
			if c := cmp.Compare(b.DurationMs, a.DurationMs); c != 0 {
				return c
			}
		case "duration_asc":
			if c := cmp.Compare(a.DurationMs, b.DurationMs); c != 0 {
				return c
			}
		default:
			if c := cmp.Compare(candidateStartUnixNano(b), candidateStartUnixNano(a)); c != 0 {
				return c
			}
		}
		return cmp.Compare(a.TraceID, b.TraceID)
	})
	return candidates
}

// SampleRootTraces fetches one recent trace per distinct root service for
// downstream metadata extraction without mixing language state into tempo.Client.
func (c *Client) SampleRootTraces(ctx context.Context, maxRoots int) ([][]models.Span, error) {
	if maxRoots <= 0 {
		maxRoots = 8
	}
	params := url.Values{}
	params.Set("limit", "400")
	params.Set("minDuration", minSearchDuration)
	searchResp, err := c.executeSearch(ctx, params)
	if err != nil {
		return nil, err
	}
	candidates := filterAndSortCandidates(searchResp.Traces)

	seenRoot := make(map[string]struct{}, maxRoots*2)
	sample := make([]string, 0, maxRoots)
	for _, t := range candidates {
		if _, dup := seenRoot[t.RootServiceName]; dup {
			continue
		}
		seenRoot[t.RootServiceName] = struct{}{}
		sample = append(sample, t.TraceID)
		if len(sample) >= maxRoots {
			break
		}
	}

	out := make([][]models.Span, len(sample))
	var wg sync.WaitGroup
	for i, id := range sample {
		wg.Go(func() {
			spans, err := c.GetTrace(ctx, id)
			if err != nil {
				slog.Warn("trace sample fetch failed", "trace_id", id, "error", err)
				return
			}
			out[i] = spans
		})
	}
	wg.Wait()
	return out, nil
}

func (c *Client) evaluateCandidateTrace(cand tempoTrace, spans []models.Span, opts SearchOptions) (trace models.Trace, rejectedStructurally bool, matched bool) {
	if len(spans) == 0 {
		return models.Trace{}, false, false
	}
	cleanSpans := make([]models.Span, 0, len(spans))
	for _, s := range spans {
		if !isSystemOrHealthSpan(s) {
			cleanSpans = append(cleanSpans, s)
		}
	}
	if len(cleanSpans) == 0 {
		return models.Trace{}, true, false
	}
	earliest := &cleanSpans[0]
	parentlessCount := 0
	for j := range cleanSpans {
		span := &cleanSpans[j]
		if span.ParentSpanID == "" {
			parentlessCount++
		}
		if span.StartTime > 0 && (earliest.StartTime == 0 || span.StartTime < earliest.StartTime) {
			earliest = span
		}
	}
	rootInferred := earliest.StartTime == 0 || earliest.ParentSpanID != "" || parentlessCount != 1
	if isSystemOrHealthSpan(*earliest) || parentlessCount > maxParentlessSpans {
		return models.Trace{}, true, false
	}
	if opts.Status != "" && !traceMatchesStatus(cleanSpans, opts.Status) {
		return models.Trace{}, false, false
	}
	if opts.Operation != "" && !traceMatchesOperation(cleanSpans, opts.Operation) {
		return models.Trace{}, false, false
	}
	if opts.TargetService != "" && !traceMatchesEdge(cleanSpans, opts.ServiceName, opts.TargetService) {
		return models.Trace{}, false, false
	}
	return models.Trace{
		TraceID:         cand.TraceID,
		RootServiceName: earliest.ServiceName,
		RootTraceName:   earliest.OperationName,
		RootInferred:    rootInferred,
		DurationMs:      cand.DurationMs,
		SpanCount:       len(cleanSpans),
		Spans:           cleanSpans,
	}, false, true
}

func serviceTraceQLClause(service string) string {
	rpcPattern := strings.ReplaceAll(regexp.QuoteMeta(service), `\-`, `[-_]?`)
	return fmt.Sprintf(`(resource.service.name = %q || span.peer.service = %q || span.server.address =~ "(?i)%s.*" || span.rpc.method =~ "(?i)(^|.*[./])%s(/.*|$)")`,
		service, service, regexp.QuoteMeta(service), rpcPattern)
}

func (c *Client) SearchTraces(ctx context.Context, namespace, serviceName string, limit int, startSec, endSec int64, status, minDuration string) ([]models.Trace, error) {
	return c.SearchTracesWithOptions(ctx, SearchOptions{
		Namespace:   namespace,
		ServiceName: serviceName,
		Limit:       limit,
		StartSec:    startSec,
		EndSec:      endSec,
		Status:      status,
		MinDuration: minDuration,
	})
}

func (c *Client) SearchTracesWithOptions(ctx context.Context, opts SearchOptions) ([]models.Trace, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 20
	}
	fetchLimit := max(limit*traceSearchOversample, minSearchCandidates)
	remainingUncached := min(max(limit*2, 40), maxUncachedFetches)
	enrichCtx, cancelEnrich := context.WithTimeout(ctx, traceEnrichBudget)
	defer cancelEnrich()

	searchWindow := func(minDur string, startSec, endSec int64, seen map[string]bool, collected []models.Trace) ([]models.Trace, error) {
		params := url.Values{}
		var conditions []string
		if opts.Namespace != "" {
			conditions = append(conditions, fmt.Sprintf(`resource.k8s.namespace.name = %q`, opts.Namespace))
		}
		if opts.ServiceName != "" {
			conditions = append(conditions, serviceTraceQLClause(opts.ServiceName))
		}
		if opts.TargetService != "" {
			conditions = append(conditions, serviceTraceQLClause(opts.TargetService))
		}
		if opts.Operation != "" {
			opRegex := "(?i).*" + regexp.QuoteMeta(opts.Operation) + ".*"
			conditions = append(conditions, fmt.Sprintf(`name =~ %q`, opRegex))
		}

		if opts.Status == "error" {
			conditions = append(conditions, traceErrorPredicate())
		} else if opts.Status != "" {
			conditions = append(conditions, fmt.Sprintf(`status = %s`, opts.Status))
		}

		if minDur != "" {
			dur, err := time.ParseDuration(minDur)
			if err != nil || dur < 0 {
				return collected, fmt.Errorf("invalid minDuration %q", minDur)
			}
			safeDur := dur.String()
			conditions = append(conditions, fmt.Sprintf(`(duration >= %s || trace:duration >= %s)`, safeDur, safeDur))
		}

		if len(conditions) > 0 {
			params.Set("q", fmt.Sprintf(`{ %s }`, strings.Join(conditions, " && ")))
		}
		params.Set("limit", strconv.Itoa(fetchLimit))
		if startSec > 0 && endSec > startSec {
			params.Set("start", strconv.FormatInt(startSec, 10))
			params.Set("end", strconv.FormatInt(endSec, 10))
		}

		searchResp, err := c.executeSearch(ctx, params)
		if err != nil && params.Get("q") != "" && opts.Status == "" {
			fallbackParams := url.Values{}
			var tags []string
			if opts.Namespace != "" {
				tags = append(tags, fmt.Sprintf("k8s.namespace.name=%s", opts.Namespace))
			}
			if opts.ServiceName != "" {
				tags = append(tags, fmt.Sprintf("service.name=%s", opts.ServiceName))
			}
			if len(tags) > 0 {
				fallbackParams.Set("tags", strings.Join(tags, " "))
			}
			fallbackParams.Set("limit", strconv.Itoa(fetchLimit))
			if minDur != "" {
				fallbackParams.Set("minDuration", minDur)
			}
			if startSec > 0 && endSec > startSec {
				fallbackParams.Set("start", strconv.FormatInt(startSec, 10))
				fallbackParams.Set("end", strconv.FormatInt(endSec, 10))
			}
			if fbResp, fbErr := c.executeSearch(ctx, fallbackParams); fbErr == nil {
				searchResp = fbResp
				err = nil
			}
		}
		if err != nil {
			return collected, err
		}

		candidates := filterAndSortCandidatesForMode(searchResp.Traces, opts.Sort)
		idx := 0
		for idx < len(candidates) && len(collected) < limit {
			var pending []tempoTrace
			for idx < len(candidates) && len(collected) < limit && len(pending) < traceFetchWorkers {
				cand := candidates[idx]
				idx++
				if seen[cand.TraceID] {
					continue
				}
				seen[cand.TraceID] = true
				if c.rejectedCache != nil {
					if _, rejected := c.rejectedCache.Get(cand.TraceID); rejected {
						continue
					}
				}
				if c.traceCache != nil {
					if spans, ok := c.traceCache.Get(cand.TraceID); ok {
						if tr, structRejected, ok := c.evaluateCandidateTrace(cand, spans, opts); structRejected {
							c.cacheRejectedTrace(cand.TraceID)
						} else if ok {
							collected = append(collected, tr)
						}
						continue
					}
				}
				if remainingUncached > 0 && enrichCtx.Err() == nil {
					remainingUncached--
					pending = append(pending, cand)
				}
			}
			if len(collected) >= limit || len(pending) == 0 {
				continue
			}

			traceSpans := make([][]models.Span, len(pending))
			var workers sync.WaitGroup
			for i, cand := range pending {
				workers.Go(func() {
					spans, err := c.GetTrace(enrichCtx, cand.TraceID)
					if err == nil {
						traceSpans[i] = spans
					} else {
						slog.Warn("could not load Tempo trace details", "trace_id", cand.TraceID, "error", err)
					}
				})
			}
			workers.Wait()

			for i, cand := range pending {
				tr, structRejected, ok := c.evaluateCandidateTrace(cand, traceSpans[i], opts)
				if structRejected {
					c.cacheRejectedTrace(cand.TraceID)
					continue
				}
				if !ok {
					continue
				}
				collected = append(collected, tr)
				if len(collected) >= limit {
					break
				}
			}
			if remainingUncached <= 0 || enrichCtx.Err() != nil {
				break
			}
		}
		return collected, nil
	}

	// Tempo /api/search returns the first `limit` traces from whichever block finishes first,
	// so querying a multi-minute window when newest-first sorting is active can jump back
	// to older compacted blocks between refreshes. Probe the trailing 60s slice first, then
	// backfill from the earlier range only when fewer than `limit` traces were found.
	const newestTailProbeSeconds int64 = 60
	searchWithQuery := func(minDur string) ([]models.Trace, error) {
		seen := make(map[string]bool)
		isNewestSort := opts.Sort == "" || opts.Sort == "newest"
		if isNewestSort && opts.StartSec > 0 && opts.EndSec-opts.StartSec > newestTailProbeSeconds {
			tailStart := max(opts.StartSec, opts.EndSec-newestTailProbeSeconds)
			collected, err := searchWindow(minDur, tailStart, opts.EndSec, seen, nil)
			if err != nil {
				return nil, err
			}
			if len(collected) < limit && tailStart > opts.StartSec && remainingUncached > 0 && enrichCtx.Err() == nil && ctx.Err() == nil {
				if backfilled, bfErr := searchWindow(minDur, opts.StartSec, tailStart, seen, collected); bfErr == nil || len(backfilled) > 0 {
					collected = backfilled
				}
			}
			sortTracesByMode(collected, opts.Sort)
			return collected, nil
		}

		collected, err := searchWindow(minDur, opts.StartSec, opts.EndSec, seen, nil)
		if err != nil {
			return nil, err
		}
		sortTracesByMode(collected, opts.Sort)
		return collected, nil
	}

	if opts.MinDuration != "" {
		return searchWithQuery(opts.MinDuration)
	}

	res, err := searchWithQuery(minSearchDuration)
	var fallbackRes []models.Trace
	var fallbackErr error
	if (err != nil || len(res) == 0) && remainingUncached > 0 && enrichCtx.Err() == nil && ctx.Err() == nil {
		fallbackRes, fallbackErr = searchWithQuery("")
	}
	return chooseSearchResult(res, err, fallbackRes, fallbackErr)
}

func traceMatchesOperation(spans []models.Span, op string) bool {
	needle := strings.ToLower(op)
	for _, s := range spans {
		if strings.Contains(strings.ToLower(s.OperationName), needle) {
			return true
		}
	}
	return false
}

func spanReferencesService(s models.Span, target string) bool {
	if strings.EqualFold(s.ServiceName, target) {
		return true
	}
	lowerTarget := strings.ToLower(target)
	for _, k := range []string{"peer.service", "server.address", "rpc.service"} {
		if v := strings.ToLower(s.Attributes[k]); v != "" && (v == lowerTarget || strings.HasPrefix(v, lowerTarget+".") || strings.Contains(v, "."+lowerTarget)) {
			return true
		}
	}
	return false
}

func traceMatchesEdge(spans []models.Span, source, target string) bool {
	if target == "" {
		return true
	}
	if source == "" {
		for _, s := range spans {
			if spanReferencesService(s, target) {
				return true
			}
		}
		return false
	}
	byID := make(map[string]models.Span, len(spans))
	hasSource := false
	hasTarget := false
	for _, s := range spans {
		byID[s.SpanID] = s
		if strings.EqualFold(s.ServiceName, source) {
			hasSource = true
		}
		if spanReferencesService(s, target) {
			hasTarget = true
		}
	}
	if !hasSource || !hasTarget {
		return false
	}
	// Prefer explicit parent -> child edge adjacency when present.
	for _, s := range spans {
		if spanReferencesService(s, target) && s.ParentSpanID != "" {
			if parent, ok := byID[s.ParentSpanID]; ok && strings.EqualFold(parent.ServiceName, source) {
				return true
			}
		}
	}
	// Fallback when spans across the trace co-occur with inferred/detached parents.
	return true
}

func traceErrorPredicate() string {
	// Guard numeric and string RPC status codes separately so an integer 0 does
	// not satisfy a string != "0" check (and vice versa) as a tautology.
	rpcCodeErr := func(attr string) string {
		return fmt.Sprintf(`(%s > 0 || (%s =~ ".+" && %s != "0" && %s != "OK"))`, attr, attr, attr, attr)
	}
	return fmt.Sprintf(
		`(status = error || span.http.status_code >= 500 || span.http.response.status_code >= 500 || %s || %s || %s || span.error = true || span.error.type != "")`,
		rpcCodeErr("span.rpc.grpc.status_code"),
		rpcCodeErr("span.rpc.status_code"),
		rpcCodeErr("span.rpc.response.status_code"),
	)
}

func traceMatchesStatus(spans []models.Span, status string) bool {
	hasErr := false
	hasOK := false
	for _, s := range spans {
		switch s.StatusCode {
		case "STATUS_CODE_ERROR", "2":
			hasErr = true
		case "STATUS_CODE_OK", "1":
			hasOK = true
		}
	}
	switch status {
	case "error":
		return hasErr
	case "ok":
		return !hasErr && hasOK
	case "unset":
		return !hasErr && !hasOK
	default:
		return true
	}
}

func candidateStartUnixNano(t tempoTrace) int64 {
	if t.StartTimeUnixNano == "" {
		return 0
	}
	v, err := strconv.ParseInt(t.StartTimeUnixNano, 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func sortTracesByStartDesc(traces []models.Trace) {
	sortTracesByMode(traces, "newest")
}

func sortTracesByMode(traces []models.Trace, sortMode string) {
	slices.SortStableFunc(traces, func(a, b models.Trace) int {
		switch sortMode {
		case "oldest":
			if c := cmp.Compare(traceEarliestSpanStart(a), traceEarliestSpanStart(b)); c != 0 {
				return c
			}
		case "duration_desc":
			if c := cmp.Compare(b.DurationMs, a.DurationMs); c != 0 {
				return c
			}
		case "duration_asc":
			if c := cmp.Compare(a.DurationMs, b.DurationMs); c != 0 {
				return c
			}
		case "spans_desc":
			if c := cmp.Compare(b.SpanCount, a.SpanCount); c != 0 {
				return c
			}
		case "spans_asc":
			if c := cmp.Compare(a.SpanCount, b.SpanCount); c != 0 {
				return c
			}
		case "errors_first":
			ae := 0
			if traceMatchesStatus(a.Spans, "error") {
				ae = 1
			}
			be := 0
			if traceMatchesStatus(b.Spans, "error") {
				be = 1
			}
			if c := cmp.Compare(be, ae); c != 0 {
				return c
			}
			if c := cmp.Compare(traceEarliestSpanStart(b), traceEarliestSpanStart(a)); c != 0 {
				return c
			}
		default:
			if c := cmp.Compare(traceEarliestSpanStart(b), traceEarliestSpanStart(a)); c != 0 {
				return c
			}
		}
		return cmp.Compare(a.TraceID, b.TraceID)
	})
}

func traceEarliestSpanStart(t models.Trace) int64 {
	var earliest int64
	for _, span := range t.Spans {
		if span.StartTime > 0 && (earliest == 0 || span.StartTime < earliest) {
			earliest = span.StartTime
		}
	}
	return earliest
}

func chooseSearchResult(primary []models.Trace, primaryErr error, fallback []models.Trace, fallbackErr error) ([]models.Trace, error) {
	if primaryErr == nil && len(primary) > 0 {
		return primary, nil
	}
	if fallbackErr == nil && len(fallback) > 0 {
		return fallback, nil
	}
	if primaryErr != nil {
		return primary, primaryErr
	}
	if fallbackErr != nil {
		return fallback, fallbackErr
	}
	return primary, nil
}

func (c *Client) cacheRejectedTrace(traceID string) {
	if c.rejectedCache == nil {
		c.rejectedCache = newRejectedCache()
	}
	c.rejectedCache.Set(traceID, struct{}{}, traceCacheTTL)
}

func cloneSpans(spans []models.Span) []models.Span {
	if spans == nil {
		return nil
	}
	cloned := make([]models.Span, len(spans))
	for i, span := range spans {
		cloned[i] = span
		if span.Attributes != nil {
			cloned[i].Attributes = maps.Clone(span.Attributes)
		}
	}
	return cloned
}

func (c *Client) Health(ctx context.Context) error {
	return httpclient.ProbeHealth(ctx, c.client, fmt.Sprintf("%s/ready", c.baseURL), "tempo")
}

func (c *Client) GetTrace(ctx context.Context, traceID string) ([]models.Span, error) {
	if c.traceCache == nil {
		c.traceCache = newTraceCache()
	}
	return c.traceCache.GetOrLoad(ctx, traceID, traceCacheTTL, func(fetchCtx context.Context) ([]models.Span, error) {
		return c.fetchTraceRemote(fetchCtx, traceID)
	})
}

func (c *Client) fetchTraceRemote(ctx context.Context, traceID string) ([]models.Span, error) {
	u := fmt.Sprintf("%s/api/traces/%s", c.baseURL, traceID)
	traceResp, err := httpclient.GetJSON[traceResponse](ctx, c.client, u, "tempo trace")
	if err != nil {
		return nil, err
	}

	var spans []models.Span
	for _, batch := range traceResp.Batches {
		serviceName := extractServiceName(batch.Resource.Attributes)
		podName := resourceAttr(batch.Resource.Attributes, "k8s.pod.name")
		if podName == "" {
			podName = resourceAttr(batch.Resource.Attributes, "service.instance.id")
		}
		nodeName := resourceAttr(batch.Resource.Attributes, "k8s.node.name")
		if nodeName == "" {
			nodeName = resourceAttr(batch.Resource.Attributes, "host.name")
		}
		nsName := resourceAttr(batch.Resource.Attributes, "k8s.namespace.name")
		containerName := resourceAttr(batch.Resource.Attributes, "k8s.container.name")
		processPID := resourceAttr(batch.Resource.Attributes, "process.pid")
		sdkLanguage := strings.TrimSpace(resourceAttr(batch.Resource.Attributes, "telemetry.sdk.language"))

		for _, scope := range batch.ScopeSpans {
			for _, raw := range scope.Spans {
				startNano, _ := strconv.ParseInt(raw.StartTimeUnixNano, 10, 64)
				endNano, _ := strconv.ParseInt(raw.EndTimeUnixNano, 10, 64)
				durNano := max(0, endNano-startNano)

				attrs := make(map[string]string)
				for _, a := range raw.Attributes {
					attrs[a.Key] = a.Value.String()
				}
				if podName != "" {
					attrs["k8s.pod.name"] = podName
				}
				if nodeName != "" {
					attrs["k8s.node.name"] = nodeName
				}
				if containerName != "" {
					attrs["k8s.container.name"] = containerName
				}
				if processPID != "" {
					attrs["process.pid"] = processPID
				}
				if sdkLanguage != "" {
					attrs["telemetry.sdk.language"] = sdkLanguage
				}

				opName := raw.Name
				if bareHTTPMethod.MatchString(opName) {
					if path := attrs["url.path"]; path != "" {
						opName = fmt.Sprintf("%s %s", raw.Name, path)
					} else if target := attrs["http.target"]; target != "" {
						opName = fmt.Sprintf("%s %s", raw.Name, target)
					} else if route := attrs["http.route"]; route != "" {
						opName = fmt.Sprintf("%s %s", raw.Name, route)
					}
				}
				if isGenericRPCName(opName) {
					if m := attrs["rpc.method"]; m != "" && m != "_OTHER" {
						opName = m
					} else if target := attrs["server.address"]; target != "" {
						system := attrs["rpc.system.name"]
						if system == "" {
							system = "rpc"
						}
						opName = fmt.Sprintf("%s %s", system, target)
					}
				}

				kind := normalizeSpanKind(raw.Kind)
				statusCode := deriveSpanStatusCode(raw.Status.Code, attrs)
				if kind != "" {
					attrs["span.kind"] = kind
				}
				span := models.Span{
					TraceID:       raw.TraceID,
					SpanID:        raw.SpanID,
					ParentSpanID:  raw.ParentSpanID,
					Kind:          kind,
					OperationName: opName,
					ServiceName:   serviceName,
					StartTime:     startNano,
					Duration:      durNano,
					StatusCode:    statusCode,
					StatusMessage: raw.Status.Message,
					PodName:       podName,
					Namespace:     nsName,
					NodeName:      nodeName,
					Attributes:    attrs,
				}
				if isSystemOrHealthSpan(span) {
					continue
				}
				spans = append(spans, span)
			}
		}
	}
	reparentOrphanSpans(spans)
	enrichGenericRPCNames(spans)
	return spans, nil
}

func normalizeOTLPStatusCode(code string) string {
	switch strings.TrimSpace(code) {
	case "", "0", "STATUS_CODE_UNSET":
		return "STATUS_CODE_UNSET"
	case "1", "STATUS_CODE_OK":
		return "STATUS_CODE_OK"
	case "2", "STATUS_CODE_ERROR":
		return "STATUS_CODE_ERROR"
	default:
		return strings.TrimSpace(code)
	}
}

func deriveSpanStatusCode(code string, attrs map[string]string) string {
	norm := normalizeOTLPStatusCode(code)
	if norm == "STATUS_CODE_ERROR" {
		return norm
	}
	if codeStr := attrs["http.response.status_code"]; codeStr != "" {
		if c, err := strconv.Atoi(codeStr); err == nil && c >= 500 {
			return "STATUS_CODE_ERROR"
		}
	}
	if codeStr := attrs["http.status_code"]; codeStr != "" {
		if c, err := strconv.Atoi(codeStr); err == nil && c >= 500 {
			return "STATUS_CODE_ERROR"
		}
	}
	for _, key := range []string{"rpc.grpc.status_code", "rpc.status_code", "rpc.response.status_code"} {
		if v := strings.TrimSpace(attrs[key]); v != "" && v != "0" && v != "OK" {
			return "STATUS_CODE_ERROR"
		}
	}
	if attrs["error"] == "true" || attrs["error.type"] != "" {
		return "STATUS_CODE_ERROR"
	}
	return norm
}

func extractServiceName(attrs []spanAttr) string {
	for _, a := range attrs {
		if a.Key == "service.name" {
			return a.Value.StringValue
		}
	}
	return "unknown"
}

func resourceAttr(attrs []spanAttr, key string) string {
	for _, a := range attrs {
		if a.Key == key {
			return a.Value.String()
		}
	}
	return ""
}
