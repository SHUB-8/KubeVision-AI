package prometheus

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"sync"

	"github.com/kubevision/backend/internal/clients/httpclient"
)

// MetricsReader defines the Prometheus telemetry seam consumed by services and handlers.
type MetricsReader interface {
	Query(ctx context.Context, query string) (json.RawMessage, error)
	QueryRange(ctx context.Context, query string, startSec, endSec, stepSec int64) (json.RawMessage, error)
	FetchWorkloadRED(ctx context.Context, namespace, window string, opts WorkloadREDOptions) (WorkloadREDSnapshot, error)
	FetchEdgeTelemetry(ctx context.Context, namespace, window string) (EdgeTelemetry, error)
	FetchEndpointTelemetry(ctx context.Context, namespace, service, window string, knownServices map[string]string) (EndpointTelemetry, error)
	FetchNamespaceEndpointMetrics(ctx context.Context, namespace, window string) (NamespaceEndpointTelemetry, error)
	FetchServiceTimeSeries(ctx context.Context, namespace, service string, startSec, endSec, stepSec int64) (ServiceTimeSeriesData, error)
	FetchPodResources(ctx context.Context, namespace string) (PodResources, error)
	FetchClusterResources(ctx context.Context) (ClusterResources, error)
	GetServiceLanguages(ctx context.Context, namespace string) (map[string]string, error)
}

type evalTimeCtxKey struct{}

// WithEvalTime binds a Unix-second evaluation timestamp to ctx so Prometheus
// instant queries evaluate historical states when inspecting custom time ranges.
func WithEvalTime(ctx context.Context, evalSec int64) context.Context {
	if evalSec <= 0 {
		return ctx
	}
	return context.WithValue(ctx, evalTimeCtxKey{}, evalSec)
}

// EvalTimeFromContext returns the Unix-second evaluation timestamp if bound.
func EvalTimeFromContext(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	if v, ok := ctx.Value(evalTimeCtxKey{}).(int64); ok && v > 0 {
		return v
	}
	return 0
}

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
	Result json.RawMessage `json:"result"`
}

func NewClient(baseURL string) *Client {
	return &Client{
		baseURL: baseURL,
		client:  httpclient.NewDefaultClient(),
	}
}

func (c *Client) Query(ctx context.Context, query string) (json.RawMessage, error) {
	params := url.Values{}
	params.Set("query", query)
	if evalSec := EvalTimeFromContext(ctx); evalSec > 0 {
		params.Set("time", strconv.FormatInt(evalSec, 10))
	}
	u := fmt.Sprintf("%s/api/v1/query?%s", c.baseURL, params.Encode())
	return c.doQuery(ctx, u, query, "query")
}

func (c *Client) QueryRange(ctx context.Context, query string, startSec, endSec, stepSec int64) (json.RawMessage, error) {
	if stepSec <= 0 {
		stepSec = 60
	}
	params := url.Values{}
	params.Set("query", query)
	params.Set("start", strconv.FormatInt(startSec, 10))
	params.Set("end", strconv.FormatInt(endSec, 10))
	params.Set("step", strconv.FormatInt(stepSec, 10)+"s")
	u := fmt.Sprintf("%s/api/v1/query_range?%s", c.baseURL, params.Encode())
	return c.doQuery(ctx, u, query, "range query")
}

func (c *Client) doQuery(ctx context.Context, fullURL, query, kind string) (json.RawMessage, error) {
	result, err := httpclient.GetJSON[queryResult](ctx, c.client, fullURL, "Prometheus "+kind)
	if err != nil {
		slog.Warn("Prometheus request failed", "kind", kind, "query", query, "error", err)
		return nil, err
	}
	if result.Status != "success" {
		wrapped := fmt.Errorf("Prometheus %s status %q: %s", kind, result.Status, result.Error)
		slog.Warn("Prometheus request failed", "kind", kind, "query", query, "error", wrapped)
		return nil, wrapped
	}
	return result.Data.Result, nil
}

// FetchParallel runs independent Prometheus queries concurrently and returns
// their raw results in order (nil on that query's error).
func FetchParallel(queries ...func() (json.RawMessage, error)) []json.RawMessage {
	results, _ := fetchParallelWithErrors(queries...)
	return results
}

func fetchParallelWithErrors(queries ...func() (json.RawMessage, error)) ([]json.RawMessage, []error) {
	results := make([]json.RawMessage, len(queries))
	errs := make([]error, len(queries))
	var wg sync.WaitGroup
	for i, q := range queries {
		wg.Go(func() {
			results[i], errs[i] = q()
		})
	}
	wg.Wait()
	return results, errs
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
	if len(raw) == 0 {
		return nil
	}
	var results []VectorResult
	if err := json.Unmarshal(raw, &results); err != nil {
		return nil
	}
	return results
}

type VectorResult struct {
	Metric map[string]string `json:"metric"`
	Value  []any             `json:"value"`
}

// TryFloatValue parses the vector sample and returns (value, true) only when the
// value is present, numeric, and finite (not NaN or Inf).
func (v VectorResult) TryFloatValue() (float64, bool) {
	if len(v.Value) < 2 {
		return 0, false
	}
	var f float64
	switch val := v.Value[1].(type) {
	case float64:
		f = val
	case string:
		parsed, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func (v VectorResult) FloatValue() float64 {
	if f, ok := v.TryFloatValue(); ok {
		return f
	}
	return 0
}

func FiniteMetricValue(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return value
}
