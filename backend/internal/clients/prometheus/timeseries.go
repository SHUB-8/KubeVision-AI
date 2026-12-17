package prometheus

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/kubevision/backend/models"
)

// MatrixResult represents a Prometheus range query series.
type MatrixResult struct {
	Metric map[string]string `json:"metric"`
	Values [][]any           `json:"values"`
}

// ServiceTimeSeriesData holds aligned RED time-series points and an optional
// latency bucket heatmap for a single service.
type ServiceTimeSeriesData struct {
	Points  []models.ServiceMetricsPoint
	Heatmap *models.LatencyHeatmapSeries
}

// ResolveServiceSeriesStep selects a range query step in seconds that keeps the
// returned point count capped at <= 120 across any window from 1m to 30d.
func ResolveServiceSeriesStep(startSec, endSec int64) int64 {
	span := max(60, endSec-startSec)
	raw := (span + 119) / 120
	for _, candidate := range []int64{15, 30, 60, 120, 300, 600, 900, 1800, 3600, 14400, 43200} {
		if raw <= candidate {
			return candidate
		}
	}
	return 43200
}

func ParseMatrix(raw json.RawMessage) ([]MatrixResult, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var results []MatrixResult
	if err := json.Unmarshal(raw, &results); err != nil {
		return nil, err
	}
	return results, nil
}

func parseSamplePair(pt []any) (int64, float64, bool) {
	if len(pt) < 2 {
		return 0, 0, false
	}
	var ts int64
	switch v := pt[0].(type) {
	case float64:
		ts = int64(v)
	case string:
		parsed, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0, 0, false
		}
		ts = parsed
	default:
		return 0, 0, false
	}
	valStr, ok := pt[1].(string)
	if !ok {
		return 0, 0, false
	}
	val, err := strconv.ParseFloat(valStr, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, 0, false
	}
	return ts, val, true
}

func extractServiceSeries(raw json.RawMessage, service string) map[int64]float64 {
	series, err := ParseMatrix(raw)
	if err != nil {
		return nil
	}
	out := make(map[int64]float64)
	for _, s := range series {
		if MetricServiceName(s.Metric) != service {
			continue
		}
		for _, pt := range s.Values {
			if ts, val, ok := parseSamplePair(pt); ok {
				out[ts] += val
			}
		}
	}
	return out
}

func extractClientTargetSeries(raw json.RawMessage, service string) map[int64]float64 {
	series, err := ParseMatrix(raw)
	if err != nil {
		return nil
	}
	out := make(map[int64]float64)
	for _, s := range series {
		target := ResolveRPCTarget(s.Metric["server_address"], s.Metric["rpc_method"], nil)
		if target != service {
			continue
		}
		for _, pt := range s.Values {
			if ts, val, ok := parseSamplePair(pt); ok {
				out[ts] += val
			}
		}
	}
	return out
}

func serverLatencyQuantileRangeQuery(namespace, rateWin, quantile string) string {
	expr := fmt.Sprintf(
		`rate({__name__=~"http_server_request_duration_seconds_bucket|rpc_server_call_duration_seconds_bucket",k8s_namespace_name=%q}[%s])`,
		namespace, rateWin,
	)
	return fmt.Sprintf(`histogram_quantile(%s, sum(%s) by (le, service_name))`, quantile, normalizeServiceNamePromQL(expr))
}

func serverLatencyBucketsRangeQuery(namespace, rateWin string) string {
	expr := fmt.Sprintf(
		`rate({__name__=~"http_server_request_duration_seconds_bucket|rpc_server_call_duration_seconds_bucket",k8s_namespace_name=%q}[%s])`,
		namespace, rateWin,
	)
	return fmt.Sprintf(`sum(%s) by (le, service_name)`, normalizeServiceNamePromQL(expr))
}

func formatBucketLabel(leStr string) string {
	if leStr == "+Inf" {
		return "+Inf"
	}
	v, err := strconv.ParseFloat(leStr, 64)
	if err != nil {
		return leStr
	}
	ms := v * 1000
	if ms < 1 {
		return fmt.Sprintf("%.2gms", ms)
	}
	if ms < 1000 {
		return fmt.Sprintf("%.0fms", ms)
	}
	return fmt.Sprintf("%.2gs", v)
}

func leSortValue(leStr string) float64 {
	if leStr == "+Inf" {
		return math.Inf(1)
	}
	v, err := strconv.ParseFloat(leStr, 64)
	if err != nil {
		return math.Inf(1)
	}
	return v
}

// FetchServiceTimeSeries queries Prometheus query_range for a service's aligned
// RED trend points and histogram bucket distribution heatmap.
func (c *Client) FetchServiceTimeSeries(ctx context.Context, namespace, service string, startSec, endSec, stepSec int64) (ServiceTimeSeriesData, error) {
	if stepSec <= 0 {
		stepSec = ResolveServiceSeriesStep(startSec, endSec)
	}
	rateWin := fmt.Sprintf("%ds", max(30, stepSec*2))

	rateQ := serviceRatesQuery(namespace, rateWin)
	errCountQ := fmt.Sprintf(
		`(sum(%s) by (service_name)) or (sum(%s) by (service_name))`,
		normalizeServiceNamePromQL(fmt.Sprintf(`rate(http_server_request_duration_seconds_count{k8s_namespace_name=%q,http_response_status_code=~"5.."}[%s])`, namespace, rateWin)),
		normalizeServiceNamePromQL(fmt.Sprintf(`rate(rpc_server_call_duration_seconds_count{k8s_namespace_name=%q,rpc_response_status_code!="OK"}[%s])`, namespace, rateWin)),
	)
	p50Q := serverLatencyQuantileRangeQuery(namespace, rateWin, "0.5")
	p95Q := serverLatencyQuantileRangeQuery(namespace, rateWin, "0.95")
	p99Q := serverLatencyQuantileRangeQuery(namespace, rateWin, "0.99")
	bucketsQ := serverLatencyBucketsRangeQuery(namespace, rateWin)
	clientRateQ := fmt.Sprintf(
		`(sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q}[%s])) by (server_address, rpc_method)) or (sum(rate({__name__=~"db_client_operation_duration_seconds_count|messaging_client_operation_duration_seconds_count",k8s_namespace_name=%q}[%s])) by (server_address))`,
		namespace, rateWin, namespace, rateWin,
	)
	clientErrQ := fmt.Sprintf(
		`(sum(rate(rpc_client_call_duration_seconds_count{k8s_namespace_name=%q,rpc_response_status_code!="OK"}[%s])) by (server_address, rpc_method)) or (sum(rate({__name__=~"db_client_operation_duration_seconds_count|messaging_client_operation_duration_seconds_count",k8s_namespace_name=%q,error_type!=""}[%s])) by (server_address))`,
		namespace, rateWin, namespace, rateWin,
	)

	raws, errs := fetchParallelWithErrors(
		func() (json.RawMessage, error) { return c.QueryRange(ctx, rateQ, startSec, endSec, stepSec) },
		func() (json.RawMessage, error) { return c.QueryRange(ctx, errCountQ, startSec, endSec, stepSec) },
		func() (json.RawMessage, error) { return c.QueryRange(ctx, p50Q, startSec, endSec, stepSec) },
		func() (json.RawMessage, error) { return c.QueryRange(ctx, p95Q, startSec, endSec, stepSec) },
		func() (json.RawMessage, error) { return c.QueryRange(ctx, p99Q, startSec, endSec, stepSec) },
		func() (json.RawMessage, error) { return c.QueryRange(ctx, bucketsQ, startSec, endSec, stepSec) },
		func() (json.RawMessage, error) { return c.QueryRange(ctx, clientRateQ, startSec, endSec, stepSec) },
		func() (json.RawMessage, error) { return c.QueryRange(ctx, clientErrQ, startSec, endSec, stepSec) },
	)

	if errs[0] != nil && errs[2] != nil && errs[3] != nil && errs[6] != nil {
		return ServiceTimeSeriesData{}, errs[0]
	}

	rates := extractServiceSeries(raws[0], service)
	errRates := extractServiceSeries(raws[1], service)
	p50 := extractServiceSeries(raws[2], service)
	p95 := extractServiceSeries(raws[3], service)
	p99 := extractServiceSeries(raws[4], service)
	clientRates := extractClientTargetSeries(raws[6], service)
	clientErrRates := extractClientTargetSeries(raws[7], service)

	tsSet := make(map[int64]struct{})
	for _, m := range []map[int64]float64{rates, errRates, p50, p95, p99, clientRates, clientErrRates} {
		for ts := range m {
			tsSet[ts] = struct{}{}
		}
	}
	timestamps := make([]int64, 0, len(tsSet))
	for ts := range tsSet {
		timestamps = append(timestamps, ts)
	}
	slices.Sort(timestamps)

	points := make([]models.ServiceMetricsPoint, 0, len(timestamps))
	for _, ts := range timestamps {
		totalRate := rates[ts]
		if totalRate <= 0 && clientRates[ts] > 0 {
			totalRate = clientRates[ts]
		}
		var errRatio float64
		if totalRate > 0 && errRates[ts] > 0 {
			errRatio = min(1.0, errRates[ts]/totalRate)
		}
		if clientRates[ts] > 0 && clientErrRates[ts] > 0 {
			clientRatio := min(1.0, clientErrRates[ts]/clientRates[ts])
			if clientRatio > errRatio {
				errRatio = clientRatio
			}
		}
		points = append(points, models.ServiceMetricsPoint{
			Timestamp:  ts,
			Rate:       totalRate,
			ErrorRate:  errRatio,
			LatencyP50: p50[ts],
			LatencyP95: p95[ts],
			LatencyP99: p99[ts],
		})
	}

	heatmap := buildLatencyHeatmap(raws[5], service, timestamps)
	return ServiceTimeSeriesData{
		Points:  points,
		Heatmap: heatmap,
	}, nil
}

func buildLatencyHeatmap(raw json.RawMessage, service string, baseTimestamps []int64) *models.LatencyHeatmapSeries {
	series, err := ParseMatrix(raw)
	if err != nil || len(series) == 0 {
		return nil
	}
	// Collect cumulative rate by le -> ts -> val for the matching service.
	byLE := make(map[string]map[int64]float64)
	tsSet := make(map[int64]struct{}, len(baseTimestamps))
	for _, ts := range baseTimestamps {
		tsSet[ts] = struct{}{}
	}
	for _, s := range series {
		if MetricServiceName(s.Metric) != service {
			continue
		}
		le := strings.TrimSpace(s.Metric["le"])
		if le == "" {
			continue
		}
		m := byLE[le]
		if m == nil {
			m = make(map[int64]float64)
			byLE[le] = m
		}
		for _, pt := range s.Values {
			if ts, val, ok := parseSamplePair(pt); ok {
				m[ts] += val
				tsSet[ts] = struct{}{}
			}
		}
	}
	if len(byLE) == 0 {
		return nil
	}

	les := make([]string, 0, len(byLE))
	for le := range byLE {
		les = append(les, le)
	}
	slices.SortFunc(les, func(a, b string) int {
		return cmp.Compare(leSortValue(a), leSortValue(b))
	})

	timestamps := make([]int64, 0, len(tsSet))
	for ts := range tsSet {
		timestamps = append(timestamps, ts)
	}
	slices.Sort(timestamps)
	if len(timestamps) == 0 {
		return nil
	}

	labels := make([]string, len(les))
	counts := make([][]float64, len(les))
	for bIdx, le := range les {
		labels[bIdx] = formatBucketLabel(le)
		row := make([]float64, len(timestamps))
		curMap := byLE[le]
		var prevMap map[int64]float64
		if bIdx > 0 {
			prevMap = byLE[les[bIdx-1]]
		}
		for tIdx, ts := range timestamps {
			delta := curMap[ts]
			if prevMap != nil {
				delta -= prevMap[ts]
			}
			if delta > 0 {
				row[tIdx] = delta
			}
		}
		counts[bIdx] = row
	}

	return &models.LatencyHeatmapSeries{
		Buckets:    labels,
		Timestamps: timestamps,
		Counts:     counts,
	}
}
