package tempo

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kubevision/backend/models"
)

// TraceReader defines the Tempo trace-store seam consumed by handlers and services.
type TraceReader interface {
	Health(ctx context.Context) error
	SearchTraces(ctx context.Context, namespace, serviceName string, limit int, startSec, endSec int64, status, minDuration string) ([]models.Trace, error)
	GetTrace(ctx context.Context, traceID string) ([]models.Span, error)
	SampleRootTraces(ctx context.Context, maxRoots int) ([][]models.Span, error)
}

type traceFlightCall struct {
	wg    sync.WaitGroup
	spans []models.Span
	err   error
}

type Client struct {
	baseURL       string
	client        *http.Client
	traceCacheMu  sync.RWMutex
	traceCache    map[string]cachedTrace
	traceFlightMu sync.Mutex
	traceFlights  map[string]*traceFlightCall
}

const (
	traceFetchWorkers     = 16
	traceCacheTTL         = 45 * time.Second
	maxTraceCacheEntries  = 256
	maxParentlessSpans    = 12
	minSearchDuration     = "2ms"
	traceSearchOversample = 6
	minSearchCandidates   = 120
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
	SpanCount         int    `json:"spanCount"`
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

func NewClient(baseURL string) *Client {
	return &Client{
		baseURL:      baseURL,
		client:       &http.Client{Timeout: 30 * time.Second},
		traceCache:   make(map[string]cachedTrace),
		traceFlights: make(map[string]*traceFlightCall),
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
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tempo search failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tempo search status %d: %s", resp.StatusCode, string(body))
	}

	var searchResp searchResponse
	if err := json.Unmarshal(body, &searchResp); err != nil {
		return nil, fmt.Errorf("failed to parse tempo response: %w", err)
	}
	return &searchResp, nil
}

func filterAndSortCandidates(raw []tempoTrace) []tempoTrace {
	candidates := make([]tempoTrace, 0, len(raw))
	for _, t := range raw {
		if !isSystemOrHealthOperation(t.RootTraceName) {
			candidates = append(candidates, t)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		si, sj := candidateStartUnixNano(candidates[i]), candidateStartUnixNano(candidates[j])
		if si == sj {
			return candidates[i].TraceID < candidates[j].TraceID
		}
		return si > sj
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
		wg.Add(1)
		go func(idx int, traceID string) {
			defer wg.Done()
			spans, err := c.GetTrace(ctx, traceID)
			if err != nil {
				slog.Warn("trace sample fetch failed", "trace_id", traceID, "error", err)
				return
			}
			out[idx] = spans
		}(i, id)
	}
	wg.Wait()
	return out, nil
}

func (c *Client) SearchTraces(ctx context.Context, namespace, serviceName string, limit int, startSec, endSec int64, status, minDuration string) ([]models.Trace, error) {
	if limit <= 0 {
		limit = 20
	}
	fetchLimit := max(limit*traceSearchOversample, minSearchCandidates)

	searchWithQuery := func(minDur string) ([]models.Trace, error) {
		params := url.Values{}
		var conditions []string
		if namespace != "" {
			conditions = append(conditions, fmt.Sprintf(`resource.k8s.namespace.name = %q`, namespace))
		}
		if serviceName != "" {
			rpcPattern := strings.ReplaceAll(regexp.QuoteMeta(serviceName), `\-`, `[-_]?`)
			serviceFilter := fmt.Sprintf(`(resource.service.name = %q || span.peer.service = %q || span.server.address =~ "(?i)%s.*" || span.rpc.method =~ "(?i)(^|.*[./])%s(/.*|$)")`,
				serviceName, serviceName, regexp.QuoteMeta(serviceName), rpcPattern)
			conditions = append(conditions, serviceFilter)
		}

		if status == "error" {
			conditions = append(conditions, traceErrorPredicate())
		} else if status != "" {
			conditions = append(conditions, fmt.Sprintf(`status = %s`, status))
		}

		if minDur != "" {
			dur, err := time.ParseDuration(minDur)
			if err != nil || dur < 0 {
				return nil, fmt.Errorf("invalid minDuration %q", minDur)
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
		if err != nil && params.Get("q") != "" && status == "" {
			fallbackParams := url.Values{}
			var tags []string
			if namespace != "" {
				tags = append(tags, fmt.Sprintf("k8s.namespace.name=%s", namespace))
			}
			if serviceName != "" {
				tags = append(tags, fmt.Sprintf("service.name=%s", serviceName))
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
			return nil, err
		}

		candidates := filterAndSortCandidates(searchResp.Traces)
		traces := []models.Trace{}
		for start := 0; start < len(candidates) && len(traces) < limit; start += traceFetchWorkers {
			end := min(start+traceFetchWorkers, len(candidates))
			traceSpans := make([][]models.Span, end-start)
			var workers sync.WaitGroup
			for i := start; i < end; i++ {
				workers.Add(1)
				go func(traceIndex int) {
					defer workers.Done()
					traceID := candidates[traceIndex].TraceID
					spans, err := c.GetTrace(ctx, traceID)
					if err == nil {
						traceSpans[traceIndex-start] = spans
					} else {
						slog.Warn("could not load Tempo trace details", "trace_id", traceID, "error", err)
					}
				}(i)
			}
			workers.Wait()

			for i, t := range candidates[start:end] {
				spans := traceSpans[i]
				if len(spans) == 0 {
					continue
				}
				cleanSpans := make([]models.Span, 0, len(spans))
				for _, s := range spans {
					if !isSystemOrHealthSpan(s) {
						cleanSpans = append(cleanSpans, s)
					}
				}
				if len(cleanSpans) == 0 {
					continue
				}
				if status != "" && !traceMatchesStatus(cleanSpans, status) {
					continue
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
					continue
				}
				traces = append(traces, models.Trace{
					TraceID:         t.TraceID,
					RootServiceName: earliest.ServiceName,
					RootTraceName:   earliest.OperationName,
					RootInferred:    rootInferred,
					DurationMs:      t.DurationMs,
					SpanCount:       len(cleanSpans),
					Spans:           cleanSpans,
				})
				if len(traces) >= limit {
					break
				}
			}
		}
		sortTracesByStartDesc(traces)
		return traces, nil
	}

	if minDuration != "" {
		return searchWithQuery(minDuration)
	}

	res, err := searchWithQuery(minSearchDuration)
	var fallbackRes []models.Trace
	var fallbackErr error
	if err != nil || len(res) == 0 {
		fallbackRes, fallbackErr = searchWithQuery("")
	}
	return chooseSearchResult(res, err, fallbackRes, fallbackErr)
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
	sort.SliceStable(traces, func(i, j int) bool {
		si, sj := traceEarliestSpanStart(traces[i]), traceEarliestSpanStart(traces[j])
		if si == sj {
			return traces[i].TraceID < traces[j].TraceID
		}
		return si > sj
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

func (c *Client) Health(ctx context.Context) error {
	u := fmt.Sprintf("%s/ready", c.baseURL)
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("tempo health check failed: %w", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("tempo unhealthy: status %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) GetTrace(ctx context.Context, traceID string) ([]models.Span, error) {
	if spans, ok := c.cachedTrace(traceID); ok {
		return spans, nil
	}

	c.traceFlightMu.Lock()
	if c.traceFlights == nil {
		c.traceFlights = make(map[string]*traceFlightCall)
	}
	if fl, ok := c.traceFlights[traceID]; ok {
		c.traceFlightMu.Unlock()
		fl.wg.Wait()
		if fl.err != nil {
			return nil, fl.err
		}
		return cloneSpans(fl.spans), nil
	}
	fl := &traceFlightCall{}
	fl.wg.Add(1)
	c.traceFlights[traceID] = fl
	c.traceFlightMu.Unlock()

	spans, err := c.fetchTraceRemote(ctx, traceID)
	c.traceFlightMu.Lock()
	fl.spans = spans
	fl.err = err
	delete(c.traceFlights, traceID)
	c.traceFlightMu.Unlock()
	fl.wg.Done()

	if err != nil {
		return nil, err
	}
	return cloneSpans(spans), nil
}

func (c *Client) fetchTraceRemote(ctx context.Context, traceID string) ([]models.Span, error) {

	u := fmt.Sprintf("%s/api/traces/%s", c.baseURL, traceID)
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tempo trace fetch failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("tempo returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var traceResp traceResponse
	if err := json.Unmarshal(body, &traceResp); err != nil {
		return nil, fmt.Errorf("failed to parse trace response: %w", err)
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
	c.cacheTrace(traceID, spans)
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
