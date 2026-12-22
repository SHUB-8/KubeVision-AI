package prometheus

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type WorkloadREDOptions struct {
	KnownServices     map[string]string
	Quantiles         []string
	IncludeEdgeErrors bool
}

type LatencyQuantileSeries struct {
	HTTPServer []VectorResult
	RPCServer  []VectorResult
	Client     []VectorResult
}

type WorkloadREDSnapshot struct {
	RatesOK            bool
	ErrorsOK           bool
	LatencyOK          bool
	ServerRates        []VectorResult
	HTTPServerRates    []VectorResult
	RPCServerRates     []VectorResult
	HTTPServerErrors   []VectorResult
	RPCServerErrors    []VectorResult
	ClientServerErrors []VectorResult
	ClientEdgeErrors   []VectorResult
	Latencies          map[string]LatencyQuantileSeries
}

type EdgeTelemetry struct {
	HTTPClientRates        []VectorResult
	RPCClientRates         []VectorResult
	InboundFlows           []VectorResult
	OutboundFlows          []VectorResult
	DBClientRates          []VectorResult
	DBClientLatencies      []VectorResult
	RPCEdgeLatencies       []VectorResult
	RPCEdgeErrors          []VectorResult
	HTTPEdgeErrors         []VectorResult
	DBEdgeErrors           []VectorResult
	HTTPServerLatencies    []VectorResult
	ClientLatencyByServer  []VectorResult
	ServerRates            []VectorResult
	RPCServerLatencies     []VectorResult
}

type EndpointQuantileSeries struct {
	Quantile string
	HTTP     []VectorResult
	RPC      []VectorResult
	DB       []VectorResult
}

type EndpointTelemetry struct {
	HTTPRates  []VectorResult
	RPCRates   map[string]float64
	HTTPErrors []VectorResult
	RPCErrors  map[string]float64
	DBRates    []VectorResult
	DBErrors   []VectorResult
	Quantiles  []EndpointQuantileSeries
}

type NamespaceEndpointQuantile struct {
	Quantile string
	HTTP     []VectorResult
	RPC      []VectorResult
}

type NamespaceEndpointTelemetry struct {
	HTTPRates  []VectorResult
	HTTPErrors []VectorResult
	RPCRates   []VectorResult
	RPCErrors  []VectorResult
	Quantiles  []NamespaceEndpointQuantile
}

type PodResources struct {
	OK           bool
	CPUUsage     map[string]float64
	MemoryUsage  map[string]float64
	CPULimits    map[string]float64
	MemoryLimits map[string]float64
}

type ClusterResources struct {
	CPUUsageCores    float64
	CPUTotalCores    float64
	MemoryUsageBytes float64
	MemoryTotalBytes float64
}

func serverAddressPattern(service string) string {
	return "^" + regexp.QuoteMeta(service) + "($|[.:])"
}

// MetricServiceName resolves the workload identity of a metric series.
// OBI 0.15+ omits service_name on RED families and provides k8s_owner_name.
func MetricServiceName(metric map[string]string) string {
	for _, k := range []string{"service_name", "k8s_owner_name", "k8s_deployment_name"} {
		if v := metric[k]; v != "" {
			return v
		}
	}
	return ""
}

// ExtractPodName extracts the pod name from standard cAdvisor or OBI label sets.
func ExtractPodName(m map[string]string) string {
	if pod := m["pod"]; pod != "" {
		return pod
	}
	return m["k8s_pod_name"]
}

func normalizeServiceLookupKey(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	lower = strings.ReplaceAll(lower, "-", "")
	lower = strings.ReplaceAll(lower, "_", "")
	return lower
}

func BuildServiceLookup(names ...string) map[string]string {
	lookup := make(map[string]string, len(names)*2)
	RegisterServiceLookupNames(lookup, names...)
	return lookup
}

func RegisterServiceLookupNames(lookup map[string]string, names ...string) {
	for _, name := range names {
		if name == "" {
			continue
		}
		exact := strings.ToLower(strings.TrimSpace(name))
		if _, exists := lookup[exact]; !exists {
			lookup[exact] = name
		}
		if norm := normalizeServiceLookupKey(name); norm != "" {
			if _, exists := lookup[norm]; !exists {
				lookup[norm] = name
			}
		}
	}
}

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

func normalizeServiceNamePromQL(inner string) string {
	return fmt.Sprintf(`label_replace(%s, "service_name", "$1", "k8s_owner_name", "(.+)")`, inner)
}

func serviceRatesQuery(namespace, window string) string {
	rateExpr := fmt.Sprintf(`rate({__name__=~"http_server_request_duration_seconds_count|rpc_server_call_duration_seconds_count|db_server_operation_duration_seconds_count",k8s_namespace_name=%q}[%s])`, namespace, window)
	return fmt.Sprintf(`sum(%s) by (service_name)`, normalizeServiceNamePromQL(rateExpr))
}

func httpServerRatesQuery(namespace, window string) string {
	rateExpr := fmt.Sprintf(`rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q}[%s])`, namespace, window)
	return fmt.Sprintf(`sum(%s) by (service_name)`, normalizeServiceNamePromQL(rateExpr))
}

func rpcServerRatesQuery(namespace, window string) string {
	rateExpr := fmt.Sprintf(`rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q}[%s])`, namespace, window)
	return fmt.Sprintf(`sum(%s) by (service_name)`, normalizeServiceNamePromQL(rateExpr))
}

func serviceHTTPLatencyQuery(namespace, window, quantile string) string {
	rateExpr := fmt.Sprintf(`rate(http_server_request_duration_seconds_bucket{k8s_namespace_name=%q}[%s])`, namespace, window)
	return fmt.Sprintf(`histogram_quantile(%s, sum(%s) by (le, service_name))`, quantile, normalizeServiceNamePromQL(rateExpr))
}

func serviceRPCLatencyQuery(namespace, window, quantile string) string {
	rateExpr := fmt.Sprintf(`rate(rpc_server_call_duration_seconds_bucket{k8s_namespace_name=%q}[%s])`, namespace, window)
	return fmt.Sprintf(`histogram_quantile(%s, sum(%s) by (le, service_name))`, quantile, normalizeServiceNamePromQL(rateExpr))
}

func clientLatencyByServerQuery(namespace, window, quantile string) string {
	return fmt.Sprintf(`histogram_quantile(%s, sum(rate({__name__=~"rpc_client_call_duration_seconds_bucket|db_client_operation_duration_seconds_bucket|messaging_client_operation_duration_seconds_bucket",k8s_namespace_name=%q}[%s])) by (le, server_address, server_service_namespace, server_k8s_namespace_name))`, quantile, namespace, window)
}

func serviceHTTPErrorsQuery(namespace, window string) string {
	total := httpServerRatesQuery(namespace, window)
	errExpr := fmt.Sprintf(`rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q,http_response_status_code=~"5.."}[%s])`, namespace, window)
	errors := fmt.Sprintf(`sum(%s) by (service_name)`, normalizeServiceNamePromQL(errExpr))
	return fmt.Sprintf(`(%s) / (%s)`, errors, total)
}

func serviceRPCErrorsQuery(namespace, window string) string {
	total := rpcServerRatesQuery(namespace, window)
	errExpr := fmt.Sprintf(`rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,rpc_response_status_code!="OK"}[%s])`, namespace, window)
	errors := fmt.Sprintf(`sum(%s) by (service_name)`, normalizeServiceNamePromQL(errExpr))
	return fmt.Sprintf(`(%s) / (%s)`, errors, total)
}

func clientErrorsByEdgeQuery(namespace, window string) string {
	total := fmt.Sprintf(`sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name, rpc_method)`, namespace, window)
	errors := fmt.Sprintf(`sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q,rpc_response_status_code!="OK"}[%s])) by (service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name, rpc_method)`, namespace, window)
	return fmt.Sprintf(`(%s) / (%s)`, errors, total)
}

func httpClientErrorsByEdgeQuery(namespace, window string) string {
	total := fmt.Sprintf(`sum(rate(http_client_request_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, k8s_owner_name, http_route, server_address, server_service_namespace, server_k8s_namespace_name)`, namespace, window)
	errors := fmt.Sprintf(`sum(rate(http_client_request_duration_seconds_count{k8s_namespace_name=%q,http_response_status_code=~"5.."}[%s])) by (service_name, k8s_owner_name, http_route, server_address, server_service_namespace, server_k8s_namespace_name)`, namespace, window)
	return fmt.Sprintf(`(%s) / (%s)`, errors, total)
}

func dbClientErrorsByEdgeQuery(namespace, window string) string {
	total := fmt.Sprintf(`sum(rate(db_client_operation_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name)`, namespace, window)
	errors := fmt.Sprintf(`sum(rate(db_client_operation_duration_seconds_count{k8s_namespace_name=%q,error_type!=""}[%s])) by (service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name)`, namespace, window)
	return fmt.Sprintf(`(%s) / (%s)`, errors, total)
}

func (c *Client) FetchWorkloadRED(ctx context.Context, namespace, window string, opts WorkloadREDOptions) (WorkloadREDSnapshot, error) {
	quantiles := opts.Quantiles
	if len(quantiles) == 0 {
		quantiles = []string{"0.95"}
	}

	queries := []func() (json.RawMessage, error){
		func() (json.RawMessage, error) { return c.Query(ctx, serviceRatesQuery(namespace, window)) },
		func() (json.RawMessage, error) { return c.Query(ctx, serviceHTTPErrorsQuery(namespace, window)) },
		func() (json.RawMessage, error) { return c.Query(ctx, serviceRPCErrorsQuery(namespace, window)) },
		func() (json.RawMessage, error) { return c.Query(ctx, httpServerRatesQuery(namespace, window)) },
		func() (json.RawMessage, error) { return c.Query(ctx, rpcServerRatesQuery(namespace, window)) },
	}
	for _, q := range quantiles {
		qVal := q
		queries = append(queries,
			func() (json.RawMessage, error) { return c.Query(ctx, serviceHTTPLatencyQuery(namespace, window, qVal)) },
			func() (json.RawMessage, error) { return c.Query(ctx, serviceRPCLatencyQuery(namespace, window, qVal)) },
			func() (json.RawMessage, error) {
				return c.Query(ctx, clientLatencyByServerQuery(namespace, window, qVal))
			},
		)
	}
	edgeErrIdx := -1
	if opts.IncludeEdgeErrors {
		edgeErrIdx = len(queries)
		queries = append(queries, func() (json.RawMessage, error) {
			return c.Query(ctx, clientErrorsByEdgeQuery(namespace, window))
		})
	}

	var (
		raws          []json.RawMessage
		errs          []error
		clientErrs    []VectorResult
		clientErrFail error
		wg            sync.WaitGroup
	)
	wg.Go(func() {
		raws, errs = fetchParallelWithErrors(queries...)
	})
	wg.Go(func() {
		clientErrs, clientErrFail = c.fetchClientErrorsByServer(ctx, namespace, window, opts.KnownServices)
	})
	wg.Wait()

	latencyOK := errs[0] == nil
	for i := range quantiles {
		base := 5 + i*3
		if errs[base] != nil || errs[base+1] != nil || errs[base+2] != nil {
			latencyOK = false
			break
		}
	}

	snap := WorkloadREDSnapshot{
		RatesOK:            errs[0] == nil,
		ErrorsOK:           errs[0] == nil && errs[1] == nil && errs[2] == nil && clientErrFail == nil,
		LatencyOK:          latencyOK,
		ServerRates:        ParseMetricEntries(raws[0]),
		HTTPServerRates:    ParseMetricEntries(raws[3]),
		RPCServerRates:     ParseMetricEntries(raws[4]),
		HTTPServerErrors:   ParseMetricEntries(raws[1]),
		RPCServerErrors:    ParseMetricEntries(raws[2]),
		ClientServerErrors: clientErrs,
		Latencies:          make(map[string]LatencyQuantileSeries, len(quantiles)),
	}
	for i, q := range quantiles {
		base := 5 + i*3
		snap.Latencies[q] = LatencyQuantileSeries{
			HTTPServer: ParseMetricEntries(raws[base]),
			RPCServer:  ParseMetricEntries(raws[base+1]),
			Client:     ParseMetricEntries(raws[base+2]),
		}
	}
	if edgeErrIdx >= 0 {
		snap.ClientEdgeErrors = ParseMetricEntries(raws[edgeErrIdx])
	}
	if errs[0] != nil {
		return snap, errs[0]
	}
	return snap, nil
}

func (c *Client) fetchClientErrorsByServer(ctx context.Context, namespace, window string, knownServices map[string]string) ([]VectorResult, error) {
	rpcBy := ` by (server_address, server_service_namespace, server_k8s_namespace_name, rpc_method)`
	nonRPCBy := ` by (server_address, server_service_namespace, server_k8s_namespace_name)`
	families := []struct{ metric, errFilter, groupBy string }{
		{"rpc_client_call_duration_seconds_count", `rpc_response_status_code!="OK"`, rpcBy},
		{"db_client_operation_duration_seconds_count", `error_type!=""`, nonRPCBy},
		{"messaging_client_operation_duration_seconds_count", `error_type!=""`, nonRPCBy},
	}

	rawTotals, totalErrs := fetchParallelWithErrors(
		func() (json.RawMessage, error) {
			return c.Query(ctx, fmt.Sprintf(`sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q}[%s]))%s`, namespace, window, rpcBy))
		},
		func() (json.RawMessage, error) {
			return c.Query(ctx, fmt.Sprintf(`sum(rate({__name__=~"db_client_operation_duration_seconds_count|messaging_client_operation_duration_seconds_count",k8s_namespace_name=%q}[%s]))%s`, namespace, window, nonRPCBy))
		},
	)
	for _, err := range totalErrs {
		if err != nil {
			return nil, err
		}
	}

	targetTotals := make(map[string]float64)
	targetMeta := make(map[string]map[string]string)
	for _, rawTot := range rawTotals {
		for _, t := range ParseMetricEntries(rawTot) {
			target := ResolveRPCTarget(t.Metric["server_address"], t.Metric["rpc_method"], knownServices)
			targetTotals[target] += t.FloatValue()
			if _, exists := targetMeta[target]; !exists {
				targetMeta[target] = map[string]string{
					"server_address":            target,
					"server_service_namespace":  t.Metric["server_service_namespace"],
					"server_k8s_namespace_name": t.Metric["server_k8s_namespace_name"],
				}
			}
		}
	}

	errQueries := make([]func() (json.RawMessage, error), len(families))
	for i, fam := range families {
		fam := fam
		errQueries[i] = func() (json.RawMessage, error) {
			return c.Query(ctx, fmt.Sprintf(`sum(rate(%s{k8s_namespace_name=%q,%s}[%s]))%s`, fam.metric, namespace, fam.errFilter, window, fam.groupBy))
		}
	}
	errRaws, errList := fetchParallelWithErrors(errQueries...)

	errSums := make(map[string]float64, len(targetTotals))
	for i, raw := range errRaws {
		if errList[i] != nil {
			return nil, errList[i]
		}
		entries, err := ParseVector(raw)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			target := ResolveRPCTarget(e.Metric["server_address"], e.Metric["rpc_method"], knownServices)
			errSums[target] += e.FloatValue()
		}
	}

	now := time.Now().Unix()
	out := make([]VectorResult, 0, len(targetTotals))
	for target, total := range targetTotals {
		ratio := 0.0
		if total > 0 {
			ratio = errSums[target] / total
		}
		out = append(out, VectorResult{
			Metric: targetMeta[target],
			Value:  []any{now, strconv.FormatFloat(FiniteMetricValue(ratio), 'f', -1, 64)},
		})
	}
	return out, nil
}

func (c *Client) FetchEdgeTelemetry(ctx context.Context, namespace, window string) (EdgeTelemetry, error) {
	httpCliQ := fmt.Sprintf(`sum(rate(http_client_request_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, k8s_owner_name, http_route, server_address, server_service_namespace, server_k8s_namespace_name)`, namespace, window)
	rpcCliQ := fmt.Sprintf(`sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name, rpc_method)`, namespace, window)
	inFlowQ := fmt.Sprintf(`sum(rate(obi_network_flow_bytes_total{k8s_dst_namespace=%q}[%s])) by (k8s_src_owner_name, k8s_dst_owner_name, k8s_src_namespace, k8s_dst_namespace, direction)`, namespace, window)
	outFlowQ := fmt.Sprintf(`sum(rate(obi_network_flow_bytes_total{k8s_src_namespace=%q,k8s_dst_namespace!=%q}[%s])) by (k8s_src_owner_name, k8s_dst_owner_name, k8s_src_namespace, k8s_dst_namespace, direction)`, namespace, namespace, window)
	dbRateQ := fmt.Sprintf(`sum(rate(db_client_operation_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name)`, namespace, window)
	dbLatQ := fmt.Sprintf(`histogram_quantile(0.95, sum(rate(db_client_operation_duration_seconds_bucket{k8s_namespace_name=%q}[%s])) by (le, service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name))`, namespace, window)
	rpcEdgeLatQ := fmt.Sprintf(`histogram_quantile(0.95, sum(rate(rpc_client_call_duration_seconds_bucket{k8s_namespace_name=%q}[%s])) by (le, service_name, k8s_owner_name, server_address, server_service_namespace, server_k8s_namespace_name, rpc_method))`, namespace, window)

	results := FetchParallel(
		func() (json.RawMessage, error) { return c.Query(ctx, httpCliQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, rpcCliQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, inFlowQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, outFlowQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, dbRateQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, dbLatQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, rpcEdgeLatQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, clientErrorsByEdgeQuery(namespace, window)) },
		func() (json.RawMessage, error) { return c.Query(ctx, httpClientErrorsByEdgeQuery(namespace, window)) },
		func() (json.RawMessage, error) { return c.Query(ctx, dbClientErrorsByEdgeQuery(namespace, window)) },
		func() (json.RawMessage, error) { return c.Query(ctx, serviceHTTPLatencyQuery(namespace, window, "0.95")) },
		func() (json.RawMessage, error) { return c.Query(ctx, clientLatencyByServerQuery(namespace, window, "0.95")) },
		func() (json.RawMessage, error) { return c.Query(ctx, serviceRatesQuery(namespace, window)) },
		func() (json.RawMessage, error) { return c.Query(ctx, serviceRPCLatencyQuery(namespace, window, "0.95")) },
	)

	return EdgeTelemetry{
		HTTPClientRates:       ParseMetricEntries(results[0]),
		RPCClientRates:        ParseMetricEntries(results[1]),
		InboundFlows:          ParseMetricEntries(results[2]),
		OutboundFlows:         ParseMetricEntries(results[3]),
		DBClientRates:         ParseMetricEntries(results[4]),
		DBClientLatencies:     ParseMetricEntries(results[5]),
		RPCEdgeLatencies:      ParseMetricEntries(results[6]),
		RPCEdgeErrors:         ParseMetricEntries(results[7]),
		HTTPEdgeErrors:        ParseMetricEntries(results[8]),
		DBEdgeErrors:          ParseMetricEntries(results[9]),
		HTTPServerLatencies:   ParseMetricEntries(results[10]),
		ClientLatencyByServer: ParseMetricEntries(results[11]),
		ServerRates:           ParseMetricEntries(results[12]),
		RPCServerLatencies:    ParseMetricEntries(results[13]),
	}, nil
}

func (c *Client) FetchEndpointTelemetry(ctx context.Context, namespace, service, window string, knownServices map[string]string) (EndpointTelemetry, error) {
	pat := serverAddressPattern(service)
	quantiles := []string{"0.5", "0.95", "0.99"}

	httpRateQ := fmt.Sprintf(`sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (http_route, http_request_method) or sum(rate(http_client_request_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q}[%s])) by (http_route, http_request_method)`, namespace, service, window, namespace, pat, window)
	httpErrTot := fmt.Sprintf(`(sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (http_route, http_request_method) or sum(rate(http_client_request_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q}[%s])) by (http_route, http_request_method))`, namespace, service, window, namespace, pat, window)
	httpErrNum := fmt.Sprintf(`(sum(rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q,http_response_status_code=~"5.."}[%s])) by (http_route, http_request_method) or sum(rate(http_client_request_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q,http_response_status_code=~"5.."}[%s])) by (http_route, http_request_method))`, namespace, service, window, namespace, pat, window)
	dbRateQ := fmt.Sprintf(`sum(rate(db_client_operation_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q}[%s])) by (db_operation_name)`, namespace, pat, window)
	dbErrQ := fmt.Sprintf(`(%s) / (%s)`, fmt.Sprintf(`sum(rate(db_client_operation_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q,error_type!=""}[%s])) by (db_operation_name)`, namespace, pat, window), dbRateQ)

	queries := make([]func() (json.RawMessage, error), 0, 4+len(quantiles)*3)
	queries = append(queries,
		func() (json.RawMessage, error) { return c.Query(ctx, httpRateQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, fmt.Sprintf(`(%s) / (%s)`, httpErrNum, httpErrTot)) },
		func() (json.RawMessage, error) { return c.Query(ctx, dbRateQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, dbErrQ) },
	)
	for _, q := range quantiles {
		qVal := q
		httpLatQ := fmt.Sprintf(`histogram_quantile(%s, sum(rate(http_server_request_duration_seconds_bucket{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (le, http_route, http_request_method)) or histogram_quantile(%s, sum(rate(http_client_request_duration_seconds_bucket{k8s_namespace_name=%q,server_address=~%q}[%s])) by (le, http_route, http_request_method))`, qVal, namespace, service, window, qVal, namespace, pat, window)
		rpcLatQ := fmt.Sprintf(`histogram_quantile(%s, sum(rate(rpc_server_call_duration_seconds_bucket{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (le, rpc_method)) or histogram_quantile(%s, sum(rate(rpc_client_call_duration_seconds_bucket{k8s_namespace_name=%q,server_address=~%q}[%s])) by (le, rpc_method))`, qVal, namespace, service, window, qVal, namespace, pat, window)
		dbLatQ := fmt.Sprintf(`histogram_quantile(%s, sum(rate(db_client_operation_duration_seconds_bucket{k8s_namespace_name=%q,server_address=~%q}[%s])) by (le, db_operation_name))`, qVal, namespace, pat, window)
		queries = append(queries,
			func() (json.RawMessage, error) { return c.Query(ctx, httpLatQ) },
			func() (json.RawMessage, error) { return c.Query(ctx, rpcLatQ) },
			func() (json.RawMessage, error) { return c.Query(ctx, dbLatQ) },
		)
	}

	var (
		results  []json.RawMessage
		errs     []error
		rpcRates map[string]float64
		rpcErrs  map[string]float64
		wg       sync.WaitGroup
	)
	wg.Go(func() { results, errs = fetchParallelWithErrors(queries...) })
	wg.Go(func() { rpcRates = c.fetchEndpointRPCRates(ctx, namespace, service, window, knownServices) })
	wg.Go(func() { rpcErrs = c.fetchEndpointRPCErrors(ctx, namespace, service, window, knownServices) })
	wg.Wait()

	out := EndpointTelemetry{
		HTTPRates:  ParseMetricEntries(results[0]),
		RPCRates:   rpcRates,
		HTTPErrors: ParseMetricEntries(results[1]),
		RPCErrors:  rpcErrs,
		DBRates:    ParseMetricEntries(results[2]),
		DBErrors:   ParseMetricEntries(results[3]),
		Quantiles:  make([]EndpointQuantileSeries, len(quantiles)),
	}
	for i, q := range quantiles {
		base := 4 + i*3
		out.Quantiles[i] = EndpointQuantileSeries{
			Quantile: q,
			HTTP:     ParseMetricEntries(results[base]),
			RPC:      ParseMetricEntries(results[base+1]),
			DB:       ParseMetricEntries(results[base+2]),
		}
	}
	for _, err := range errs {
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func (c *Client) fetchEndpointRPCRates(ctx context.Context, namespace, service, window string, knownServices map[string]string) map[string]float64 {
	if len(knownServices) == 0 {
		query := fmt.Sprintf(`sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (rpc_method) or sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q}[%s])) by (rpc_method)`, namespace, service, window, namespace, serverAddressPattern(service), window)
		raw, _ := c.Query(ctx, query)
		out := make(map[string]float64)
		for _, e := range ParseMetricEntries(raw) {
			if m := e.Metric["rpc_method"]; m != "" {
				out[m] += e.FloatValue()
			}
		}
		return out
	}
	srvQ := fmt.Sprintf(`sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (rpc_method)`, namespace, service, window)
	cliQ := fmt.Sprintf(`sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (rpc_method, server_address)`, namespace, window)
	res := FetchParallel(
		func() (json.RawMessage, error) { return c.Query(ctx, srvQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, cliQ) },
	)
	return mergeEndpointRPCSeries(res[0], res[1], service, knownServices)
}

func (c *Client) fetchEndpointRPCErrors(ctx context.Context, namespace, service, window string, knownServices map[string]string) map[string]float64 {
	if len(knownServices) == 0 {
		total := fmt.Sprintf(`(sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q}[%s])) by (rpc_method) or sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q}[%s])) by (rpc_method))`, namespace, service, window, namespace, serverAddressPattern(service), window)
		errors := fmt.Sprintf(`(sum(rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,k8s_owner_name=%q,rpc_response_status_code!="OK"}[%s])) by (rpc_method) or sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q,server_address=~%q,rpc_response_status_code!="OK"}[%s])) by (rpc_method))`, namespace, service, window, namespace, serverAddressPattern(service), window)
		raw, _ := c.Query(ctx, fmt.Sprintf(`(%s) / (%s)`, errors, total))
		out := make(map[string]float64)
		for _, e := range ParseMetricEntries(raw) {
			if m := e.Metric["rpc_method"]; m != "" {
				out[m] = e.FloatValue()
			}
		}
		return out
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

func mergeEndpointRPCSeries(srvRaw, cliRaw json.RawMessage, service string, knownServices map[string]string) map[string]float64 {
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
		if strings.EqualFold(resolveClientAddressTarget(entry.Metric["server_address"], m, knownServices), service) {
			cliMethods[m] += entry.FloatValue()
		}
	}
	for m, v := range cliMethods {
		if _, hasSrv := methods[m]; !hasSrv {
			methods[m] = v
		}
	}
	return methods
}

func mergeEndpointRPCErrorRatios(srvTotRaw, srvErrRaw, cliTotRaw, cliErrRaw json.RawMessage, service string, knownServices map[string]string) map[string]float64 {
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
		if m != "" && strings.EqualFold(resolveClientAddressTarget(entry.Metric["server_address"], m, knownServices), service) {
			cliTot[m] += entry.FloatValue()
		}
	}
	for _, entry := range ParseMetricEntries(cliErrRaw) {
		m := entry.Metric["rpc_method"]
		if m != "" && strings.EqualFold(resolveClientAddressTarget(entry.Metric["server_address"], m, knownServices), service) {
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
		tot := max(srvTot[m], cliTot[m])
		errRate := max(srvErr[m], cliErr[m])
		if tot > 0 && errRate > 0 {
			ratios[m] = min(1.0, errRate/tot)
		}
	}
	return ratios
}

func (c *Client) FetchNamespaceEndpointMetrics(ctx context.Context, namespace, window string) (NamespaceEndpointTelemetry, error) {
	httpRateExpr := fmt.Sprintf(`rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q}[%s])`, namespace, window)
	httpErrExpr := fmt.Sprintf(`rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q,http_response_status_code=~"5.."}[%s])`, namespace, window)
	rpcRateExpr := fmt.Sprintf(`rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q}[%s])`, namespace, window)
	rpcErrExpr := fmt.Sprintf(`rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,rpc_response_status_code!="OK"}[%s])`, namespace, window)

	httpRateQ := fmt.Sprintf(`sum(%s) by (service_name, http_route, http_request_method)`, normalizeServiceNamePromQL(httpRateExpr))
	httpErrNum := fmt.Sprintf(`sum(%s) by (service_name, http_route, http_request_method)`, normalizeServiceNamePromQL(httpErrExpr))
	rpcRateQ := fmt.Sprintf(`sum(%s) by (service_name, rpc_method)`, normalizeServiceNamePromQL(rpcRateExpr))
	rpcErrNum := fmt.Sprintf(`sum(%s) by (service_name, rpc_method)`, normalizeServiceNamePromQL(rpcErrExpr))

	quantiles := []string{"0.5", "0.95", "0.99"}
	queries := make([]func() (json.RawMessage, error), 0, 4+len(quantiles)*2)
	queries = append(queries,
		func() (json.RawMessage, error) { return c.Query(ctx, httpRateQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, fmt.Sprintf(`(%s) / (%s)`, httpErrNum, httpRateQ)) },
		func() (json.RawMessage, error) { return c.Query(ctx, rpcRateQ) },
		func() (json.RawMessage, error) { return c.Query(ctx, fmt.Sprintf(`(%s) / (%s)`, rpcErrNum, rpcRateQ)) },
	)
	for _, q := range quantiles {
		qVal := q
		httpBucket := fmt.Sprintf(`rate(http_server_request_duration_seconds_bucket{k8s_namespace_name=%q}[%s])`, namespace, window)
		rpcBucket := fmt.Sprintf(`rate(rpc_server_call_duration_seconds_bucket{k8s_namespace_name=%q}[%s])`, namespace, window)
		httpLatQ := fmt.Sprintf(`histogram_quantile(%s, sum(%s) by (le, service_name, http_route, http_request_method))`, qVal, normalizeServiceNamePromQL(httpBucket))
		rpcLatQ := fmt.Sprintf(`histogram_quantile(%s, sum(%s) by (le, service_name, rpc_method))`, qVal, normalizeServiceNamePromQL(rpcBucket))
		queries = append(queries,
			func() (json.RawMessage, error) { return c.Query(ctx, httpLatQ) },
			func() (json.RawMessage, error) { return c.Query(ctx, rpcLatQ) },
		)
	}

	results := FetchParallel(queries...)
	out := NamespaceEndpointTelemetry{
		HTTPRates:  ParseMetricEntries(results[0]),
		HTTPErrors: ParseMetricEntries(results[1]),
		RPCRates:   ParseMetricEntries(results[2]),
		RPCErrors:  ParseMetricEntries(results[3]),
		Quantiles:  make([]NamespaceEndpointQuantile, len(quantiles)),
	}
	for i, q := range quantiles {
		base := 4 + i*2
		out.Quantiles[i] = NamespaceEndpointQuantile{
			Quantile: q,
			HTTP:     ParseMetricEntries(results[base]),
			RPC:      ParseMetricEntries(results[base+1]),
		}
	}
	return out, nil
}

func (c *Client) FetchPodResources(ctx context.Context, namespace string) (PodResources, error) {
	raws, errs := fetchParallelWithErrors(
		func() (json.RawMessage, error) {
			return c.Query(ctx, fmt.Sprintf(`sum by (pod, k8s_pod_name) (rate(container_cpu_usage_seconds_total{namespace=~%q,container!="",container!="POD"}[2m]))`, namespace))
		},
		func() (json.RawMessage, error) {
			return c.Query(ctx, fmt.Sprintf(`sum by (pod, k8s_pod_name) (container_memory_working_set_bytes{namespace=~%q,container!="",container!="POD"})`, namespace))
		},
		func() (json.RawMessage, error) {
			return c.Query(ctx, fmt.Sprintf(`sum by (pod, k8s_pod_name) (kube_pod_container_resource_limits{namespace=~%q,resource="cpu"})`, namespace))
		},
		func() (json.RawMessage, error) {
			return c.Query(ctx, fmt.Sprintf(`sum by (pod, k8s_pod_name) (kube_pod_container_resource_limits{namespace=~%q,resource="memory"})`, namespace))
		},
	)

	podMap := func(raw json.RawMessage) map[string]float64 {
		out := make(map[string]float64)
		for _, r := range ParseMetricEntries(raw) {
			if pod := ExtractPodName(r.Metric); pod != "" {
				out[pod] = r.FloatValue()
			}
		}
		return out
	}

	res := PodResources{
		OK:           errs[0] == nil && errs[1] == nil && errs[2] == nil && errs[3] == nil,
		CPUUsage:     podMap(raws[0]),
		MemoryUsage:  podMap(raws[1]),
		CPULimits:    podMap(raws[2]),
		MemoryLimits: podMap(raws[3]),
	}
	for _, err := range errs {
		if err != nil {
			return res, err
		}
	}
	return res, nil
}

func (c *Client) FetchClusterResources(ctx context.Context) (ClusterResources, error) {
	results, errs := fetchParallelWithErrors(
		func() (json.RawMessage, error) { return c.Query(ctx, `sum(rate(node_cpu_seconds_total{mode!="idle"}[2m]))`) },
		func() (json.RawMessage, error) {
			return c.Query(ctx, `count(count by (instance, cpu) (node_cpu_seconds_total))`)
		},
		func() (json.RawMessage, error) { return c.Query(ctx, `sum(node_memory_MemTotal_bytes - node_memory_MemAvailable_bytes)`) },
		func() (json.RawMessage, error) { return c.Query(ctx, `sum(node_memory_MemTotal_bytes)`) },
	)
	firstVal := func(raw json.RawMessage) float64 {
		entries := ParseMetricEntries(raw)
		if len(entries) > 0 {
			return entries[0].FloatValue()
		}
		return 0
	}
	res := ClusterResources{
		CPUUsageCores:    firstVal(results[0]),
		CPUTotalCores:    firstVal(results[1]),
		MemoryUsageBytes: firstVal(results[2]),
		MemoryTotalBytes: firstVal(results[3]),
	}
	for _, err := range errs {
		if err != nil {
			return res, err
		}
	}
	return res, nil
}

func (c *Client) GetServiceLanguages(ctx context.Context, namespace string) (map[string]string, error) {
	query := fmt.Sprintf(`target_info{k8s_namespace_name=%q,telemetry_sdk_language!=""}`, namespace)
	raw, err := c.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	return ParseServiceLanguages(raw), nil
}

// ParseServiceLanguages maps a target_info instant vector to service language pairs.
func ParseServiceLanguages(raw json.RawMessage) map[string]string {
	results, err := ParseVector(raw)
	if err != nil {
		return nil
	}
	languages := make(map[string]string, len(results))
	for _, result := range results {
		service := strings.TrimSpace(MetricServiceName(result.Metric))
		language := strings.ToLower(strings.TrimSpace(result.Metric["telemetry_sdk_language"]))
		if service == "" || language == "" {
			continue
		}
		languages[service] = language
	}
	return languages
}
