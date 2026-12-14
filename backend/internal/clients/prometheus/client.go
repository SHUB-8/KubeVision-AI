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
	"strconv"
	"strings"
	"sync"
	"time"
)

// MetricsReader defines the Prometheus telemetry seam consumed by services and handlers.
type MetricsReader interface {
	Query(ctx context.Context, query string) (json.RawMessage, error)
	FetchWorkloadRED(ctx context.Context, namespace, window string, opts WorkloadREDOptions) (WorkloadREDSnapshot, error)
	FetchEdgeTelemetry(ctx context.Context, namespace, window string) (EdgeTelemetry, error)
	FetchEndpointTelemetry(ctx context.Context, namespace, service, window string, knownServices map[string]string) (EndpointTelemetry, error)
	FetchNamespaceEndpointMetrics(ctx context.Context, namespace, window string) (NamespaceEndpointTelemetry, error)
	FetchPodResources(ctx context.Context, namespace string) (PodResources, error)
	FetchClusterResources(ctx context.Context) (ClusterResources, error)
	GetServiceLanguages(ctx context.Context, namespace string) (map[string]string, error)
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
	ResultType string          `json:"resultType"`
	Result     json.RawMessage `json:"result"`
}

func NewClient(baseURL string) *Client {
	return &Client{
		baseURL: baseURL,
		client:  &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *Client) Query(ctx context.Context, query string) (json.RawMessage, error) {
	u := fmt.Sprintf("%s/api/v1/query?query=%s", c.baseURL, url.QueryEscape(query))
	return c.doQuery(ctx, u, query, "query")
}

func (c *Client) QueryRange(ctx context.Context, query, start, end, step string) (json.RawMessage, error) {
	params := url.Values{}
	params.Set("query", query)
	params.Set("start", start)
	params.Set("end", end)
	params.Set("step", step)
	u := c.baseURL + "/api/v1/query_range?" + params.Encode()
	return c.doQuery(ctx, u, query, "range query")
}

func (c *Client) doQuery(ctx context.Context, fullURL, query, kind string) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", fullURL, nil)
	if err != nil {
		slog.Warn("could not build Prometheus request", "kind", kind, "query", query, "error", err)
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		wrapped := fmt.Errorf("prometheus %s failed: %w", kind, err)
		slog.Warn("Prometheus request failed", "kind", kind, "query", query, "error", wrapped)
		return nil, wrapped
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		slog.Warn("could not read Prometheus response", "kind", kind, "query", query, "error", err)
		return nil, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		wrapped := fmt.Errorf("Prometheus returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		slog.Warn("Prometheus request failed", "kind", kind, "query", query, "error", wrapped)
		return nil, wrapped
	}
	var result queryResult
	if err := json.Unmarshal(body, &result); err != nil {
		slog.Warn("could not decode Prometheus response", "kind", kind, "query", query, "error", err)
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
		wg.Add(1)
		go func(i int, q func() (json.RawMessage, error)) {
			defer wg.Done()
			results[i], errs[i] = q()
		}(i, q)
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
