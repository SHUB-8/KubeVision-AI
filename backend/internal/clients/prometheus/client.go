package prometheus

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Client struct {
	baseURL string
	client  *http.Client
}

type queryResult struct {
	Status string    `json:"status"`
	Data   queryData `json:"data"`
	Error  string    `json:"error"`
}

type queryData struct {
	ResultType string          `json:"resultType"`
	Result     json.RawMessage `json:"result"`
}

func NewClient(baseURL string) *Client {
	return &Client{
		baseURL: baseURL,
		client:  &http.Client{Timeout: 30 * time.Second},
	}
}

func serverAddressPattern(service string) string {
	return "^" + regexp.QuoteMeta(service) + "($|[.:])"
}

func (c *Client) Query(ctx context.Context, query string) (json.RawMessage, error) {
	u := fmt.Sprintf("%s/api/v1/query?query=%s", c.baseURL, url.QueryEscape(query))
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		slog.Warn("could not build Prometheus query request", "query", query, "error", err)
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		wrapped := fmt.Errorf("prometheus query failed: %w", err)
		slog.Warn("Prometheus query failed", "query", query, "error", wrapped)
		return nil, wrapped
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		slog.Warn("could not read Prometheus query response", "query", query, "error", err)
		return nil, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		wrapped := fmt.Errorf("Prometheus returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		slog.Warn("Prometheus query failed", "query", query, "error", wrapped)
		return nil, wrapped
	}
	var result queryResult
	if err := json.Unmarshal(body, &result); err != nil {
		slog.Warn("could not decode Prometheus query response", "query", query, "error", err)
		return nil, err
	}
	if result.Status != "success" {
		wrapped := fmt.Errorf("Prometheus query status %q: %s", result.Status, result.Error)
		slog.Warn("Prometheus query failed", "query", query, "error", wrapped)
		return nil, wrapped
	}
	return result.Data.Result, nil
}

func (c *Client) QueryRange(ctx context.Context, query, start, end, step string) (json.RawMessage, error) {
	params := url.Values{}
	params.Set("query", query)
	params.Set("start", start)
	params.Set("end", end)
	params.Set("step", step)
	req, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+"/api/v1/query_range?"+params.Encode(), nil)
	if err != nil {
		slog.Warn("could not build Prometheus range query request", "query", query, "error", err)
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		wrapped := fmt.Errorf("prometheus range query failed: %w", err)
		slog.Warn("Prometheus range query failed", "query", query, "error", wrapped)
		return nil, wrapped
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		slog.Warn("could not read Prometheus range query response", "query", query, "error", err)
		return nil, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		wrapped := fmt.Errorf("Prometheus returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		slog.Warn("Prometheus range query failed", "query", query, "error", wrapped)
		return nil, wrapped
	}
	var result queryResult
	if err := json.Unmarshal(body, &result); err != nil {
		slog.Warn("could not decode Prometheus range query response", "query", query, "error", err)
		return nil, err
	}
	if result.Status != "success" {
		wrapped := fmt.Errorf("Prometheus range query status %q: %s", result.Status, result.Error)
		slog.Warn("Prometheus range query failed", "query", query, "error", wrapped)
		return nil, wrapped
	}
	return result.Data.Result, nil
}

// FetchParallel runs independent Prometheus queries concurrently and returns
// their raw results in order (nil on that query's error). The dashboard
// handlers fire 7-11 of these per request; run sequentially at 100-250ms per
// round trip that serialized latency was the app's main bottleneck.
func FetchParallel(queries ...func() (json.RawMessage, error)) []json.RawMessage {
	results := make([]json.RawMessage, len(queries))
	var wg sync.WaitGroup
	for i, q := range queries {
		wg.Add(1)
		go func(i int, q func() (json.RawMessage, error)) {
			defer wg.Done()
			results[i], _ = q()
		}(i, q)
	}
	wg.Wait()
	return results
}

// MetricServiceName resolves the workload identity of a metric series.
// OBI 0.15 stopped exporting service.name as a metric-level label on the RED
// families (it moved to resource attributes only — pkg/export/attributes/
// attr_defs.go pins ServiceName: false in the app attribute group), while
// Pre-1.0 releases always carried service_name and the k8s metadata decorator always
// provides k8s_owner_name. Every query therefore groups by BOTH labels and
// readers resolve identity through this chain:
// service_name -> k8s_owner_name -> k8s_deployment_name.
func MetricServiceName(metric map[string]string) string {
	for _, k := range []string{"service_name", "k8s_owner_name", "k8s_deployment_name"} {
		if v := metric[k]; v != "" {
			return v
		}
	}
	return ""
}

func (c *Client) GetServiceRates(ctx context.Context, namespace, window string) (json.RawMessage, error) {
	// OBI emits a separate server-side metric family per protocol: HTTP
	// requests, gRPC calls, DB/Redis operations (RESP, SQL, Mongo), messaging.
	// Sum them all so a service shows traffic whichever protocol it speaks.
	// Datastore rates are credible (client- and server-side counts agree);
	// only the db_server DURATION histogram is broken on persistent
	// connections — latency never comes from this query.
	query := fmt.Sprintf(`sum(rate({__name__=~"http_server_request_duration_seconds_count|rpc_server_call_duration_seconds_count|db_server_operation_duration_seconds_count",k8s_namespace_name=%q}[%s])) by (k8s_owner_name) or sum(rate({__name__=~"http_server_request_duration_seconds_count|rpc_server_call_duration_seconds_count|db_server_operation_duration_seconds_count",k8s_namespace_name=%q}[%s])) by (service_name)`, namespace, window, namespace, window)
	return c.Query(ctx, query)
}

func (c *Client) GetServiceLatency(ctx context.Context, namespace, window, quantile string) (json.RawMessage, error) {
	query := fmt.Sprintf(`histogram_quantile(%s, sum(rate(http_server_request_duration_seconds_bucket{k8s_namespace_name=%q}[%s])) by (le, k8s_owner_name)) or histogram_quantile(%s, sum(rate(http_server_request_duration_seconds_bucket{k8s_namespace_name=%q}[%s])) by (le, service_name))`, quantile, namespace, window, quantile, namespace, window)
	return c.Query(ctx, query)
}

func (c *Client) GetEndpointMetrics(ctx context.Context, namespace, service, window string) (json.RawMessage, error) {
	query := fmt.Sprintf(`sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (http_route, http_request_method) or sum(rate(http_client_request_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q}[%s])) by (http_route, http_request_method)`, namespace, service, window, namespace, serverAddressPattern(service), window)
	return c.Query(ctx, query)
}

// GetEndpointErrors returns the 5xx fraction of requests per endpoint
// (0 = all healthy, 1 = every request failing).
func (c *Client) GetEndpointErrors(ctx context.Context, namespace, service, window string) (json.RawMessage, error) {
	total := fmt.Sprintf(`(sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (http_route, http_request_method) or sum(rate(http_client_request_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q}[%s])) by (http_route, http_request_method))`, namespace, service, window, namespace, serverAddressPattern(service), window)
	errors := fmt.Sprintf(`(sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q,http_response_status_code=~"5.."}[%s])) by (http_route, http_request_method) or sum(rate(http_client_request_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q,http_response_status_code=~"5.."}[%s])) by (http_route, http_request_method))`, namespace, service, window, namespace, serverAddressPattern(service), window)
	return c.Query(ctx, fmt.Sprintf(`(%s) / (%s)`, errors, total))
}

// GetServiceErrors returns the 5xx fraction of requests per service.
func (c *Client) GetServiceErrors(ctx context.Context, namespace, window string) (json.RawMessage, error) {
	total := fmt.Sprintf(`sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (k8s_owner_name) or sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name)`, namespace, window, namespace, window)
	errors := fmt.Sprintf(`sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q,http_response_status_code=~"5.."}[%s])) by (k8s_owner_name) or sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q,http_response_status_code=~"5.."}[%s])) by (service_name)`, namespace, window, namespace, window)
	return c.Query(ctx, fmt.Sprintf(`(%s) / (%s)`, errors, total))
}

// GetServiceRPCErrors returns the fraction of gRPC calls whose status is not
// "OK" (OBI reports the canonical gRPC status name, not the numeric code).
func (c *Client) GetServiceRPCErrors(ctx context.Context, namespace, window string) (json.RawMessage, error) {
	total := fmt.Sprintf(`sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (k8s_owner_name) or sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name)`, namespace, window, namespace, window)
	errors := fmt.Sprintf(`sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,rpc_response_status_code!="OK"}[%s])) by (k8s_owner_name) or sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,rpc_response_status_code!="OK"}[%s])) by (service_name)`, namespace, window, namespace, window)
	return c.Query(ctx, fmt.Sprintf(`(%s) / (%s)`, errors, total))
}

// GetServiceRPCLatency returns a gRPC latency quantile per service.
func (c *Client) GetServiceRPCLatency(ctx context.Context, namespace, window, quantile string) (json.RawMessage, error) {
	query := fmt.Sprintf(`histogram_quantile(%s, sum(rate(rpc_server_call_duration_seconds_bucket{k8s_namespace_name=%q}[%s])) by (le, k8s_owner_name)) or histogram_quantile(%s, sum(rate(rpc_server_call_duration_seconds_bucket{k8s_namespace_name=%q}[%s])) by (le, service_name))`, quantile, namespace, window, quantile, namespace, window)
	return c.Query(ctx, query)
}

// GetNamespaceHTTPEndpointRates returns HTTP server request rates per (service, route, method).
func (c *Client) GetNamespaceHTTPEndpointRates(ctx context.Context, namespace, window string) (json.RawMessage, error) {
	query := fmt.Sprintf(`sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (k8s_owner_name, http_route, http_request_method) or sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, http_route, http_request_method)`, namespace, window, namespace, window)
	return c.Query(ctx, query)
}

// GetNamespaceHTTPEndpointErrors returns 5xx error fractions per (service, route, method).
func (c *Client) GetNamespaceHTTPEndpointErrors(ctx context.Context, namespace, window string) (json.RawMessage, error) {
	total := fmt.Sprintf(`(sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (k8s_owner_name, http_route, http_request_method) or sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, http_route, http_request_method))`, namespace, window, namespace, window)
	errs := fmt.Sprintf(`(sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q,http_response_status_code=~"5.."}[%s])) by (k8s_owner_name, http_route, http_request_method) or sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q,http_response_status_code=~"5.."}[%s])) by (service_name, http_route, http_request_method))`, namespace, window, namespace, window)
	return c.Query(ctx, fmt.Sprintf(`(%s) / (%s)`, errs, total))
}

// GetNamespaceHTTPEndpointLatency returns an HTTP latency quantile per (service, route, method).
func (c *Client) GetNamespaceHTTPEndpointLatency(ctx context.Context, namespace, window, quantile string) (json.RawMessage, error) {
	query := fmt.Sprintf(`histogram_quantile(%s, sum(rate(http_server_request_duration_seconds_bucket{k8s_namespace_name=%q}[%s])) by (le, k8s_owner_name, http_route, http_request_method)) or histogram_quantile(%s, sum(rate(http_server_request_duration_seconds_bucket{k8s_namespace_name=%q}[%s])) by (le, service_name, http_route, http_request_method))`, quantile, namespace, window, quantile, namespace, window)
	return c.Query(ctx, query)
}

// GetNamespaceRPCEndpointRates returns gRPC server call rates per (service, rpc_method).
func (c *Client) GetNamespaceRPCEndpointRates(ctx context.Context, namespace, window string) (json.RawMessage, error) {
	query := fmt.Sprintf(`sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (k8s_owner_name, rpc_method) or sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, rpc_method)`, namespace, window, namespace, window)
	return c.Query(ctx, query)
}

// GetNamespaceRPCEndpointErrors returns non-OK gRPC error fractions per (service, rpc_method).
func (c *Client) GetNamespaceRPCEndpointErrors(ctx context.Context, namespace, window string) (json.RawMessage, error) {
	total := fmt.Sprintf(`(sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (k8s_owner_name, rpc_method) or sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, rpc_method))`, namespace, window, namespace, window)
	errs := fmt.Sprintf(`(sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,rpc_response_status_code!="OK"}[%s])) by (k8s_owner_name, rpc_method) or sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,rpc_response_status_code!="OK"}[%s])) by (service_name, rpc_method))`, namespace, window, namespace, window)
	return c.Query(ctx, fmt.Sprintf(`(%s) / (%s)`, errs, total))
}

// GetNamespaceRPCEndpointLatency returns a gRPC latency quantile per (service, rpc_method).
func (c *Client) GetNamespaceRPCEndpointLatency(ctx context.Context, namespace, window, quantile string) (json.RawMessage, error) {
	query := fmt.Sprintf(`histogram_quantile(%s, sum(rate(rpc_server_call_duration_seconds_bucket{k8s_namespace_name=%q}[%s])) by (le, k8s_owner_name, rpc_method)) or histogram_quantile(%s, sum(rate(rpc_server_call_duration_seconds_bucket{k8s_namespace_name=%q}[%s])) by (le, service_name, rpc_method))`, quantile, namespace, window, quantile, namespace, window)
	return c.Query(ctx, query)
}

// normalizeServiceLookupKey strips punctuation differences (-/_) so protobuf
// gRPC service names like "PaymentService" or "RecommendationService" match
// Kubernetes service names ("paymentservice" or "payment-service").
func normalizeServiceLookupKey(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	lower = strings.ReplaceAll(lower, "-", "")
	lower = strings.ReplaceAll(lower, "_", "")
	return lower
}

// BuildServiceLookup constructs a normalized name → canonical K8s service map.
func BuildServiceLookup(names ...string) map[string]string {
	lookup := make(map[string]string, len(names)*2)
	RegisterServiceLookupNames(lookup, names...)
	return lookup
}

// RegisterServiceLookupNames merges additional canonical service names into lookup.
func RegisterServiceLookupNames(lookup map[string]string, names ...string) {
	for _, name := range names {
		if name == "" {
			continue
		}
		exact := strings.ToLower(strings.TrimSpace(name))
		if _, exists := lookup[exact]; !exists {
			lookup[exact] = name
		}
		norm := normalizeServiceLookupKey(name)
		if norm != "" {
			if _, exists := lookup[norm]; !exists {
				lookup[norm] = name
			}
		}
	}
}

// ResolveRPCTarget corrects client-side gRPC server_address misattribution.
// When a Kubernetes destination workload has 0 running pods or a TCP dial fails,
// eBPF/OBI can stamp server_address with an adjacent workload while keeping the
// true protobuf service in rpc_method (e.g. "hipstershop.PaymentService/Charge").
// When rpc_method resolves unambiguously to a known cluster service, prefer it.
func ResolveRPCTarget(serverAddress, rpcMethod string, knownServices map[string]string) string {
	if rpcMethod == "" || rpcMethod == "_OTHER" || len(knownServices) == 0 {
		return serverAddress
	}
	trimmed := strings.TrimPrefix(rpcMethod, "/")
	slash := strings.IndexByte(trimmed, '/')
	if slash <= 0 {
		return serverAddress
	}
	protoSvc := trimmed[:slash]
	if dot := strings.LastIndexByte(protoSvc, '.'); dot >= 0 {
		protoSvc = protoSvc[dot+1:]
	}
	if canonical, ok := knownServices[strings.ToLower(protoSvc)]; ok {
		return canonical
	}
	if canonical, ok := knownServices[normalizeServiceLookupKey(protoSvc)]; ok {
		return canonical
	}
	return serverAddress
}

// GetEndpointRPCMetrics returns the gRPC call rate per method (from server metrics or client calls targeting this service).
func (c *Client) GetEndpointRPCMetrics(ctx context.Context, namespace, service, window string, knownServices map[string]string) (json.RawMessage, error) {
	if len(knownServices) == 0 {
		query := fmt.Sprintf(`sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (rpc_method) or sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q}[%s])) by (rpc_method)`, namespace, service, window, namespace, serverAddressPattern(service), window)
		return c.Query(ctx, query)
	}
	srvQ := fmt.Sprintf(`sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (rpc_method)`, namespace, service, window)
	cliQ := fmt.Sprintf(`sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (rpc_method, server_address)`, namespace, window)
	res := FetchParallel(
		func() (json.RawMessage, error) { return c.Query(ctx, srvQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, cliQ) },
	)
	return mergeEndpointRPCSeries(res[0], res[1], service, knownServices)
}

// GetEndpointRPCErrors returns the fraction of gRPC calls per method whose
// status is not "OK".
func (c *Client) GetEndpointRPCErrors(ctx context.Context, namespace, service, window string, knownServices map[string]string) (json.RawMessage, error) {
	if len(knownServices) == 0 {
		total := fmt.Sprintf(`(sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (rpc_method) or sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q}[%s])) by (rpc_method))`, namespace, service, window, namespace, serverAddressPattern(service), window)
		errors := fmt.Sprintf(`(sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q,rpc_response_status_code!="OK"}[%s])) by (rpc_method) or sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q,rpc_response_status_code!="OK"}[%s])) by (rpc_method))`, namespace, service, window, namespace, serverAddressPattern(service), window)
		return c.Query(ctx, fmt.Sprintf(`(%s) / (%s)`, errors, total))
	}
	srvTotQ := fmt.Sprintf(`sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (rpc_method)`, namespace, service, window)
	srvErrQ := fmt.Sprintf(`sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q,rpc_response_status_code!="OK"}[%s])) by (rpc_method)`, namespace, service, window)
	cliTotQ := fmt.Sprintf(`sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (rpc_method, server_address)`, namespace, window)
	cliErrQ := fmt.Sprintf(`sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q,rpc_response_status_code!="OK"}[%s])) by (rpc_method, server_address)`, namespace, window)
	res := FetchParallel(
		func() (json.RawMessage, error) { return c.Query(ctx, srvTotQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, srvErrQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, cliTotQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, cliErrQ) },
	)
	return mergeEndpointRPCErrorRatios(res[0], res[1], res[2], res[3], service, knownServices)
}

func mergeEndpointRPCSeries(srvRaw, cliRaw json.RawMessage, service string, knownServices map[string]string) (json.RawMessage, error) {
	methods := make(map[string]float64)
	for _, entry := range ParseMetricEntries(srvRaw) {
		if m := entry.Metric["rpc_method"]; m != "" {
			methods[m] += entry.FloatValue()
		}
	}
	cliMethods := make(map[string]float64)
	for _, entry := range ParseMetricEntries(cliRaw) {
		m := entry.Metric["rpc_method"]
		if m == "" {
			continue
		}
		target := resolveClientAddressTarget(entry.Metric["server_address"], m, knownServices)
		if strings.EqualFold(target, service) {
			cliMethods[m] += entry.FloatValue()
		}
	}
	for m, v := range cliMethods {
		if _, hasSrv := methods[m]; !hasSrv {
			methods[m] = v
		}
	}
	return marshalRPCMethodVector(methods)
}

func mergeEndpointRPCErrorRatios(srvTotRaw, srvErrRaw, cliTotRaw, cliErrRaw json.RawMessage, service string, knownServices map[string]string) (json.RawMessage, error) {
	srvTot := make(map[string]float64)
	srvErr := make(map[string]float64)
	for _, entry := range ParseMetricEntries(srvTotRaw) {
		if m := entry.Metric["rpc_method"]; m != "" {
			srvTot[m] += entry.FloatValue()
		}
	}
	for _, entry := range ParseMetricEntries(srvErrRaw) {
		if m := entry.Metric["rpc_method"]; m != "" {
			srvErr[m] += entry.FloatValue()
		}
	}
	cliTot := make(map[string]float64)
	cliErr := make(map[string]float64)
	for _, entry := range ParseMetricEntries(cliTotRaw) {
		m := entry.Metric["rpc_method"]
		if m == "" {
			continue
		}
		target := resolveClientAddressTarget(entry.Metric["server_address"], m, knownServices)
		if strings.EqualFold(target, service) {
			cliTot[m] += entry.FloatValue()
		}
	}
	for _, entry := range ParseMetricEntries(cliErrRaw) {
		m := entry.Metric["rpc_method"]
		if m == "" {
			continue
		}
		target := resolveClientAddressTarget(entry.Metric["server_address"], m, knownServices)
		if strings.EqualFold(target, service) {
			cliErr[m] += entry.FloatValue()
		}
	}

	ratios := make(map[string]float64)
	allMethods := make(map[string]struct{}, len(srvTot)+len(cliTot))
	for m := range srvTot {
		allMethods[m] = struct{}{}
	}
	for m := range cliTot {
		allMethods[m] = struct{}{}
	}
	for m := range allMethods {
		tot := srvTot[m]
		if cliTot[m] > tot {
			tot = cliTot[m]
		}
		errRate := srvErr[m]
		if cliErr[m] > errRate {
			errRate = cliErr[m]
		}
		if tot > 0 && errRate > 0 {
			r := errRate / tot
			if r > 1 {
				r = 1
			}
			ratios[m] = r
		}
	}
	return marshalRPCMethodVector(ratios)
}

func resolveClientAddressTarget(serverAddress, rpcMethod string, knownServices map[string]string) string {
	clean := serverAddress
	if colon := strings.IndexByte(clean, ':'); colon > 0 {
		clean = clean[:colon]
	}
	if dot := strings.IndexByte(clean, '.'); dot > 0 {
		clean = clean[:dot]
	}
	return ResolveRPCTarget(clean, rpcMethod, knownServices)
}

func marshalRPCMethodVector(methods map[string]float64) (json.RawMessage, error) {
	now := time.Now().Unix()
	out := make([]map[string]any, 0, len(methods))
	for method, val := range methods {
		out = append(out, map[string]any{
			"metric": map[string]string{"rpc_method": method},
			"value":  []any{now, strconv.FormatFloat(FiniteMetricValue(val), 'f', -1, 64)},
		})
	}
	return json.Marshal(out)
}

// GetEndpointRPCLatency returns a gRPC latency quantile per method.
func (c *Client) GetEndpointRPCLatency(ctx context.Context, namespace, service, window, quantile string) (json.RawMessage, error) {
	query := fmt.Sprintf(`histogram_quantile(%s, sum(rate(rpc_server_call_duration_seconds_bucket{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (le, rpc_method)) or histogram_quantile(%s, sum(rate(rpc_client_call_duration_seconds_bucket{k8s_namespace_name=%q,server_address=~%q}[%s])) by (le, rpc_method))`, quantile, namespace, service, window, quantile, namespace, serverAddressPattern(service), window)
	return c.Query(ctx, query)
}

// GetEndpointLatency returns a latency quantile (p50/p95/p99) per endpoint.
func (c *Client) GetEndpointLatency(ctx context.Context, namespace, service, window, quantile string) (json.RawMessage, error) {
	query := fmt.Sprintf(`histogram_quantile(%s, sum(rate(http_server_request_duration_seconds_bucket{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (le, http_route, http_request_method)) or histogram_quantile(%s, sum(rate(http_client_request_duration_seconds_bucket{k8s_namespace_name=%q,server_address=~%q}[%s])) by (le, http_route, http_request_method))`, quantile, namespace, service, window, quantile, namespace, serverAddressPattern(service), window)
	return c.Query(ctx, query)
}

func (c *Client) GetClientMetrics(ctx context.Context, namespace, window string) (json.RawMessage, error) {
	query := fmt.Sprintf(`sum(rate(http_client_request_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, k8s_owner_name, http_route, server_address, server_service_namespace, server_k8s_namespace_name)`, namespace, window)
	return c.Query(ctx, query)
}

func (c *Client) GetRPCClientMetrics(ctx context.Context, namespace, window string) (json.RawMessage, error) {
	query := fmt.Sprintf(`sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name, rpc_method)`, namespace, window)
	return c.Query(ctx, query)
}

// GetClientLatencyByEdge returns p95 latency for each client->server interaction edge
func (c *Client) GetClientLatencyByEdge(ctx context.Context, namespace, window, quantile string) (json.RawMessage, error) {
	query := fmt.Sprintf(`histogram_quantile(%s, sum(rate(rpc_client_call_duration_seconds_bucket{k8s_namespace_name=%q}[%s])) by (le, service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name, rpc_method))`, quantile, namespace, window)
	return c.Query(ctx, query)
}

// GetClientLatencyByServer returns a latency quantile for each target server
// address as observed by its CALLERS, across every client-side protocol
// family: gRPC (rpc_client_*), databases (db_client_*: Redis RESP, SQL, Mongo)
// and messaging (messaging_client_*). This is the only credible latency for
// datastores: their server-side histogram mis-pairs operations on persistent
// connections (see GetDBServerLatency). The source must be surfaced as
// SourceClientObserved, not SourceMetrics.
func (c *Client) GetClientLatencyByServer(ctx context.Context, namespace, window, quantile string) (json.RawMessage, error) {
	query := fmt.Sprintf(`histogram_quantile(%s, sum(rate({__name__=~"rpc_client_call_duration_seconds_bucket|db_client_operation_duration_seconds_bucket|messaging_client_operation_duration_seconds_bucket",k8s_namespace_name=%q}[%s])) by (le, server_address, server_service_namespace, server_k8s_namespace_name))`, quantile, namespace, window)
	return c.Query(ctx, query)
}

// GetClientErrorsByServer returns the fraction of failed operations per target
// server address as observed by its callers. Each family signals failure in a
// different label (gRPC: rpc_response_status_code != "OK"; DB and messaging:
// error_type), and a single AND-combined selector would exclude the other
// families' series, so the terms are queried separately and merged here.
func (c *Client) GetClientErrorsByServer(ctx context.Context, namespace, window string, knownServices map[string]string) (json.RawMessage, error) {
	rpcBy := ` by (server_address, server_service_namespace, server_k8s_namespace_name, rpc_method)`
	nonRPCBy := ` by (server_address, server_service_namespace, server_k8s_namespace_name)`
	families := []struct{ metric, errFilter, groupBy string }{
		{"rpc_client_call_duration_seconds_count", `rpc_response_status_code!="OK"`, rpcBy},
		{"db_client_operation_duration_seconds_count", `error_type!=""`, nonRPCBy},
		{"messaging_client_operation_duration_seconds_count", `error_type!=""`, nonRPCBy},
	}

	rawTotals := FetchParallel(
		func() (json.RawMessage, error) {
			return c.Query(ctx, fmt.Sprintf(`sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q}[%s]))%s`, namespace, window, rpcBy))
		},
		func() (json.RawMessage, error) {
			return c.Query(ctx, fmt.Sprintf(`sum(rate({__name__=~"db_client_operation_duration_seconds_count|messaging_client_operation_duration_seconds_count",k8s_namespace_name=%q}[%s]))%s`, namespace, window, nonRPCBy))
		},
	)

	targetTotals := make(map[string]float64)
	targetMeta := make(map[string]map[string]string)
	for _, rawTot := range rawTotals {
		var entries []promInstantVector
		if len(rawTot) == 0 || json.Unmarshal(rawTot, &entries) != nil {
			continue
		}
		for _, t := range entries {
			target := ResolveRPCTarget(t.Metric["server_address"], t.Metric["rpc_method"], knownServices)
			targetTotals[target] += t.Value
			if _, exists := targetMeta[target]; !exists {
				targetMeta[target] = map[string]string{
					"server_address":            target,
					"server_service_namespace":  t.Metric["server_service_namespace"],
					"server_k8s_namespace_name": t.Metric["server_k8s_namespace_name"],
				}
			}
		}
	}

	errSums := make(map[string]float64, len(targetTotals))
	for _, fam := range families {
		errQ := fmt.Sprintf(`sum(rate(%s{k8s_namespace_name=%q,%s}[%s]))%s`, fam.metric, namespace, fam.errFilter, window, fam.groupBy)
		raw, err := c.Query(ctx, errQ)
		if err != nil {
			return nil, err
		}
		var entries []promInstantVector
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, err
		}
		for _, e := range entries {
			target := ResolveRPCTarget(e.Metric["server_address"], e.Metric["rpc_method"], knownServices)
			errSums[target] += e.Value
		}
	}

	now := time.Now().Unix()
	out := make([]map[string]any, 0, len(targetTotals))
	for target, total := range targetTotals {
		ratio := 0.0
		if total > 0 {
			ratio = errSums[target] / total
		}
		out = append(out, map[string]any{
			"metric": targetMeta[target],
			"value":  []any{now, strconv.FormatFloat(FiniteMetricValue(ratio), 'f', -1, 64)},
		})
	}
	return json.Marshal(out)
}

// promInstantVector is one series of a Prometheus instant-vector response,
// whose value arrives as [<unix_ts>, "<string>"].
type promInstantVector struct {
	Metric map[string]string `json:"metric"`
	Value  float64           `json:"-"`
}

func (v *promInstantVector) UnmarshalJSON(b []byte) error {
	var raw struct {
		Metric map[string]string `json:"metric"`
		Value  []json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	v.Metric = raw.Metric
	if len(raw.Value) == 2 {
		var s string
		if err := json.Unmarshal(raw.Value[1], &s); err == nil {
			v.Value, _ = strconv.ParseFloat(s, 64)
		}
	}
	return nil
}

// GetClientErrorsByEdge returns the error rate for each client->server interaction edge
func (c *Client) GetClientErrorsByEdge(ctx context.Context, namespace, window string) (json.RawMessage, error) {
	total := fmt.Sprintf(`sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name, rpc_method)`, namespace, window)
	errors := fmt.Sprintf(`sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q,rpc_response_status_code!="OK"}[%s])) by (service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name, rpc_method)`, namespace, window)
	return c.Query(ctx, fmt.Sprintf(`(%s) / (%s)`, errors, total))
}

// GetNetworkFlows returns eBPF network flow rates targeting the namespace (bytes/sec)
func (c *Client) GetNetworkFlows(ctx context.Context, namespace, window string) (json.RawMessage, error) {
	query := fmt.Sprintf(`sum(rate(obi_network_flow_bytes_total{k8s_dst_namespace=%q}[%s])) by (k8s_src_owner_name, k8s_dst_owner_name, k8s_src_namespace, k8s_dst_namespace, direction)`, namespace, window)
	return c.Query(ctx, query)
}

// GetOutboundNetworkFlows returns eBPF network flow rates originating in the namespace
func (c *Client) GetOutboundNetworkFlows(ctx context.Context, namespace, window string) (json.RawMessage, error) {
	query := fmt.Sprintf(`sum(rate(obi_network_flow_bytes_total{k8s_src_namespace=%q}[%s])) by (k8s_src_owner_name, k8s_dst_owner_name, k8s_src_namespace, k8s_dst_namespace, direction)`, namespace, window)
	return c.Query(ctx, query)
}

// --- Database / cache traffic -------------------------------------------------
//
// OBI parses DB wire protocols (Redis RESP, SQL, MongoDB, ...) and emits
// db_client_operation_duration_seconds on the CALLER and
// db_server_operation_duration_seconds on the database process itself. These
// families are the only source of latency for a datastore: it speaks RESP/TCP,
// not HTTP or gRPC, so no http_*/rpc_* histogram covers it. Without them a
// cache like redis-cart reports a borrowed request rate and NO latency at all.

// GetDBClientRates returns the measured call rate per (caller, database) pair.
func (c *Client) GetDBClientRates(ctx context.Context, namespace, window string) (json.RawMessage, error) {
	query := fmt.Sprintf(`sum(rate(db_client_operation_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name)`, namespace, window)
	return c.Query(ctx, query)
}

// GetDBClientLatency returns the caller-observed latency quantile per
// (caller, database) pair.
func (c *Client) GetDBClientLatency(ctx context.Context, namespace, window, quantile string) (json.RawMessage, error) {
	query := fmt.Sprintf(`histogram_quantile(%s, sum(rate(db_client_operation_duration_seconds_bucket{k8s_namespace_name=%q}[%s])) by (le, service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name))`, quantile, namespace, window)
	return c.Query(ctx, query)
}

// GetEndpointDBMetrics returns the datastore operation rate per command
// (db_operation_name: GET, SET, CLIENT, ...), observed on the callers that
// target this datastore.
func (c *Client) GetEndpointDBMetrics(ctx context.Context, namespace, service, window string) (json.RawMessage, error) {
	query := fmt.Sprintf(`sum(rate(db_client_operation_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q}[%s])) by (db_operation_name)`, namespace, serverAddressPattern(service), window)
	return c.Query(ctx, query)
}

// GetEndpointDBErrors returns the fraction of failed operations per command as
// seen by the callers. OBI marks failures with error_type / db_response_status
// ("ERR"); healthy series carry no such label.
func (c *Client) GetEndpointDBErrors(ctx context.Context, namespace, service, window string) (json.RawMessage, error) {
	total := fmt.Sprintf(`sum(rate(db_client_operation_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q}[%s])) by (db_operation_name)`, namespace, serverAddressPattern(service), window)
	errors := fmt.Sprintf(`sum(rate(db_client_operation_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q,error_type!=""}[%s])) by (db_operation_name)`, namespace, serverAddressPattern(service), window)
	return c.Query(ctx, fmt.Sprintf(`(%s) / (%s)`, errors, total))
}

// GetEndpointDBLatency returns a caller-observed latency quantile per
// datastore command.
func (c *Client) GetEndpointDBLatency(ctx context.Context, namespace, service, window, quantile string) (json.RawMessage, error) {
	query := fmt.Sprintf(`histogram_quantile(%s, sum(rate(db_client_operation_duration_seconds_bucket{k8s_namespace_name=%q,server_address=~%q}[%s])) by (le, db_operation_name))`, quantile, namespace, serverAddressPattern(service), window)
	return c.Query(ctx, query)
}

// GetServiceLanguages returns service_name -> runtime language from the
// target_info series OBI exports for every instrumented process.
//
// telemetry_sdk_language is a direct observation: OBI writes the language it
// detected in the target process (or the language an SDK-instrumented service
// declares for itself), never its own Go exporter runtime. Because the series
// exists for every discovered process, this does not depend on somebody having
// opened the Traces view, unlike the trace-resource fallback.
func (c *Client) GetServiceLanguages(ctx context.Context, namespace string) (map[string]string, error) {
	query := fmt.Sprintf(`target_info{k8s_namespace_name=%q,telemetry_sdk_language!=""}`, namespace)
	raw, err := c.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	return ParseServiceLanguages(raw), nil
}

// --- Pod & Cluster Resource Metrics (cAdvisor / KSM / Node Exporter) ---------

// GetPodCPUUsage returns current CPU usage rate in cores per pod.
func (c *Client) GetPodCPUUsage(ctx context.Context, namespace string) (json.RawMessage, error) {
	query := fmt.Sprintf(`sum by (pod, k8s_pod_name) (rate(container_cpu_usage_seconds_total{namespace=~%q,container!="",container!="POD"}[2m]))`, namespace)
	return c.Query(ctx, query)
}

// GetPodMemoryUsage returns current memory working set in bytes per pod.
func (c *Client) GetPodMemoryUsage(ctx context.Context, namespace string) (json.RawMessage, error) {
	query := fmt.Sprintf(`sum by (pod, k8s_pod_name) (container_memory_working_set_bytes{namespace=~%q,container!="",container!="POD"})`, namespace)
	return c.Query(ctx, query)
}

// GetPodCPULimits returns configured CPU limits in cores per pod.
func (c *Client) GetPodCPULimits(ctx context.Context, namespace string) (json.RawMessage, error) {
	query := fmt.Sprintf(`sum by (pod, k8s_pod_name) (kube_pod_container_resource_limits{namespace=~%q,resource="cpu"})`, namespace)
	return c.Query(ctx, query)
}

// GetPodMemoryLimits returns configured memory limits in bytes per pod.
func (c *Client) GetPodMemoryLimits(ctx context.Context, namespace string) (json.RawMessage, error) {
	query := fmt.Sprintf(`sum by (pod, k8s_pod_name) (kube_pod_container_resource_limits{namespace=~%q,resource="memory"})`, namespace)
	return c.Query(ctx, query)
}

// GetClusterCPUUsage returns cluster-wide non-idle CPU core usage.
func (c *Client) GetClusterCPUUsage(ctx context.Context) (float64, error) {
	raw, err := c.Query(ctx, `sum(rate(node_cpu_seconds_total{mode!="idle"}[2m]))`)
	if err != nil {
		return 0, err
	}
	entries := ParseMetricEntries(raw)
	if len(entries) > 0 {
		return entries[0].FloatValue(), nil
	}
	return 0, nil
}

// GetClusterCPUTotal returns cluster-wide total logical CPU cores.
func (c *Client) GetClusterCPUTotal(ctx context.Context) (float64, error) {
	raw, err := c.Query(ctx, `count(count by (cpu) (node_cpu_seconds_total))`)
	if err != nil {
		return 0, err
	}
	entries := ParseMetricEntries(raw)
	if len(entries) > 0 {
		return entries[0].FloatValue(), nil
	}
	return 0, nil
}

// GetClusterMemoryUsage returns cluster-wide used memory in bytes.
func (c *Client) GetClusterMemoryUsage(ctx context.Context) (float64, error) {
	raw, err := c.Query(ctx, `sum(node_memory_MemTotal_bytes - node_memory_MemAvailable_bytes)`)
	if err != nil {
		return 0, err
	}
	entries := ParseMetricEntries(raw)
	if len(entries) > 0 {
		return entries[0].FloatValue(), nil
	}
	return 0, nil
}

// GetClusterMemoryTotal returns cluster-wide total memory in bytes.
func (c *Client) GetClusterMemoryTotal(ctx context.Context) (float64, error) {
	raw, err := c.Query(ctx, `sum(node_memory_MemTotal_bytes)`)
	if err != nil {
		return 0, err
	}
	entries := ParseMetricEntries(raw)
	if len(entries) > 0 {
		return entries[0].FloatValue(), nil
	}
	return 0, nil
}

// ExtractPodName extracts the pod name from standard cAdvisor or OBI label sets.
func ExtractPodName(m map[string]string) string {
	if pod := m["pod"]; pod != "" {
		return pod
	}
	return m["k8s_pod_name"]
}

// ParseServiceLanguages maps a target_info instant vector to service language
// pairs. Series without a usable service name or language are skipped rather
// than guessed.
func ParseServiceLanguages(raw json.RawMessage) map[string]string {
	results, err := ParseVector(raw)
	if err != nil {
		return nil
	}
	languages := make(map[string]string, len(results))
	for _, result := range results {
		service := strings.TrimSpace(result.Metric["service_name"])
		language := strings.ToLower(strings.TrimSpace(result.Metric["telemetry_sdk_language"]))
		if service == "" || language == "" {
			continue
		}
		languages[service] = language
	}
	return languages
}

func ParseVector(raw json.RawMessage) ([]VectorResult, error) {
	var results []VectorResult
	if err := json.Unmarshal(raw, &results); err != nil {
		return nil, err
	}
	return results, nil
}

// ParseMetricEntries unmarshals a vector response, returning an empty slice on error.
func ParseMetricEntries(raw json.RawMessage) []VectorResult {
	var results []VectorResult
	if err := json.Unmarshal(raw, &results); err != nil {
		return nil
	}
	return results
}

type VectorResult struct {
	Metric map[string]string `json:"metric"`
	Value  []interface{}     `json:"value"`
}

func (v VectorResult) FloatValue() float64 {
	if len(v.Value) >= 2 {
		switch val := v.Value[1].(type) {
		case float64:
			return FiniteMetricValue(val)
		case string:
			if f, err := strconv.ParseFloat(val, 64); err == nil {
				return FiniteMetricValue(f)
			}
		}
	}
	return 0
}

func FiniteMetricValue(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return value
}
