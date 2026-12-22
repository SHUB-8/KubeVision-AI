package loki

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kubevision/backend/internal/clients/httpclient"
	"github.com/kubevision/backend/models"
)

type Client struct {
	baseURL string
	client  *http.Client
}

type lokiResponse struct {
	Status string   `json:"status"`
	Data   lokiData `json:"data"`
}

type lokiData struct {
	Result []lokiStream `json:"result"`
}

type lokiStream struct {
	Stream map[string]string `json:"stream"`
	Values [][]string        `json:"values"`
}

func NewClient(baseURL string) *Client {
	return &Client{
		baseURL: baseURL,
		client:  httpclient.NewDefaultClient(),
	}
}

func (c *Client) QueryRange(ctx context.Context, logQL string, start, end string, limit int) ([]models.LogEntry, error) {
	return c.QueryRangeWithDirection(ctx, logQL, start, end, limit, "backward")
}

func (c *Client) QueryRangeWithDirection(ctx context.Context, logQL string, start, end string, limit int, direction string) ([]models.LogEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	if direction != "forward" {
		direction = "backward"
	}
	params := url.Values{}
	params.Set("query", logQL)
	params.Set("start", start)
	params.Set("end", end)
	params.Set("limit", fmt.Sprintf("%d", limit))
	params.Set("direction", direction)

	u := fmt.Sprintf("%s/loki/api/v1/query_range?%s", c.baseURL, params.Encode())
	lokiResp, err := httpclient.GetJSON[lokiResponse](ctx, c.client, u, "Loki range query")
	if err != nil {
		slog.Warn("Loki range query failed", "query", logQL, "error", err)
		return nil, err
	}
	if lokiResp.Status != "success" {
		wrapped := fmt.Errorf("Loki query status %q", lokiResp.Status)
		slog.Warn("Loki range query failed", "query", logQL, "error", wrapped)
		return nil, wrapped
	}

	entries := []models.LogEntry{}
	for _, stream := range lokiResp.Data.Result {
		for _, val := range stream.Values {
			if len(val) >= 2 {
				entries = append(entries, models.LogEntry{
					Timestamp: val[0],
					Stream:    stream.Stream["job"],
					Labels:    stream.Stream,
					Line:      normalizeLogLine(val[1]),
				})
			}
		}
	}

	// Loki returns one sorted list per stream; flattening them as-is yields a
	// stream-major order that reads as shuffled once several pods are queried
	// together. Merge by timestamp respecting the requested query direction.
	slices.SortStableFunc(entries, func(a, b models.LogEntry) int {
		ti, tiErr := strconv.ParseInt(a.Timestamp, 10, 64)
		tj, tjErr := strconv.ParseInt(b.Timestamp, 10, 64)
		if direction == "forward" {
			if tiErr != nil || tjErr != nil {
				return cmp.Compare(a.Timestamp, b.Timestamp)
			}
			return cmp.Compare(ti, tj)
		}
		if tiErr != nil || tjErr != nil {
			return cmp.Compare(b.Timestamp, a.Timestamp)
		}
		return cmp.Compare(tj, ti)
	})
	if len(entries) > limit {
		entries = entries[:limit]
	}
	return entries, nil
}

// BuildLogQLForPods selects an exact deduplicated list of pod names in a namespace.
func BuildLogQLForPods(namespace string, pods []string, filter string) string {
	selectors := fmt.Sprintf(`kubernetes_namespace_name=%s`, strconv.Quote(namespace))
	seen := make(map[string]struct{}, len(pods))
	patterns := make([]string, 0, len(pods))
	for _, pod := range pods {
		pod = strings.TrimSpace(pod)
		if pod == "" {
			continue
		}
		if _, ok := seen[pod]; ok {
			continue
		}
		seen[pod] = struct{}{}
		patterns = append(patterns, regexp.QuoteMeta(pod))
	}
	if len(patterns) > 0 {
		slices.Sort(patterns)
		selectors += fmt.Sprintf(`, kubernetes_pod_name=~%s`, strconv.Quote("^("+strings.Join(patterns, "|")+")$"))
	}
	return appendLogQLFilters(selectors, filter)
}

// BuildLogQLForServices selects the pods of several services in one query.
// A failing call is frequently logged by the callee rather than the service the
// user navigated from, so trace-scoped log lookups must span every participant.
func BuildLogQLForServices(namespace string, services []string, filter string) string {
	selectors := fmt.Sprintf(`kubernetes_namespace_name=%s`, strconv.Quote(namespace))
	patterns := make([]string, 0, len(services))
	for _, service := range services {
		service = strings.TrimSpace(service)
		if service == "" {
			continue
		}
		patterns = append(patterns, regexp.QuoteMeta(service)+"($|[-.]).*")
	}
	if len(patterns) > 0 {
		selectors += fmt.Sprintf(`, kubernetes_pod_name=~%s`, strconv.Quote("("+strings.Join(patterns, "|")+")"))
	}
	return appendLogQLFilters(selectors, filter)
}

func BuildLogQL(namespace, pod, filter string) string {
	// Label keys produced by Fluent Bit's Loki output Label_Keys
	// $kubernetes['...'] accessors: fluent-bit prefixes nested record keys
	// with the map name, giving kubernetes_namespace_name /
	// kubernetes_pod_name / kubernetes_container_name.
	selectors := fmt.Sprintf(`kubernetes_namespace_name=%s`, strconv.Quote(namespace))
	if pod != "" {
		// Loki fully anchors every regex matcher (Prometheus semantics), so an
		// embedded "^" makes the pattern unmatchable and a bare suffix group
		// can never span the rest of the pod name. The explicit ".*" tail is
		// what lets a service name ("checkoutservice") match its pods
		// ("checkoutservice-5b79d4bb8b-hcbcb") and a full pod name match itself.
		podPattern := regexp.QuoteMeta(pod) + "($|[-.]).*"
		selectors += fmt.Sprintf(`, kubernetes_pod_name=~%s`, strconv.Quote(podPattern))
	}
	return appendLogQLFilters(selectors, filter)
}

func appendLogQLFilters(selectors, filter string) string {
	query := fmt.Sprintf(`{%s}`, selectors)
	if filter != "" {
		f := filter
		if !strings.HasPrefix(f, "(?") {
			f = "(?i)" + f
		}
		query += fmt.Sprintf(` |~ %s`, strconv.Quote(f))
	}
	return query
}

// Health probes Loki via a cheap labels query. It uses /loki/api/v1/labels
// (not /ready) because that path is also proxied by the loki-gateway nginx
// config that the Helm chart deploys in front of Loki.
func (c *Client) Health(ctx context.Context) error {
	return httpclient.ProbeHealth(ctx, c.client, fmt.Sprintf("%s/loki/api/v1/labels?limit=1", c.baseURL), "loki")
}

type lokiLabelValuesResponse struct {
	Status string   `json:"status"`
	Data   []string `json:"data"`
}

// GetPodLabelValues discovers pod names seen in Loki for namespace during [start, end] (Unix ns).
func (c *Client) GetPodLabelValues(ctx context.Context, namespace, start, end string) ([]string, error) {
	params := url.Values{}
	params.Set("query", fmt.Sprintf(`{kubernetes_namespace_name=%s}`, strconv.Quote(namespace)))
	if start != "" {
		params.Set("start", start)
	}
	if end != "" {
		params.Set("end", end)
	}
	u := fmt.Sprintf("%s/loki/api/v1/label/kubernetes_pod_name/values?%s", c.baseURL, params.Encode())
	resp, err := httpclient.GetJSON[lokiLabelValuesResponse](ctx, c.client, u, "Loki pod label values")
	if err != nil {
		return nil, err
	}
	if resp.Status != "success" {
		return nil, fmt.Errorf("Loki label values status %q", resp.Status)
	}
	return resp.Data, nil
}

// normalizeLogLine unwraps structured log envelopes. Fluent Bit forwards some
// containers' output as the full record JSON (with embedded kubernetes
// metadata); the actual message lives in the "log" field.
func normalizeLogLine(line string) string {
	trimmed := strings.TrimSpace(line)
	var envelope struct {
		Log *string `json:"log"`
	}
	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		if err := json.Unmarshal([]byte(trimmed), &envelope); err == nil && envelope.Log != nil {
			return strings.TrimRight(*envelope.Log, "\n\r")
		}
	}
	return line
}

type lokiMatrixResponse struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	Data   struct {
		Result []struct {
			Metric map[string]string `json:"metric"`
			Values [][]any           `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

// ResolveLogVolumeStep resolves the effective step string and duration in seconds for a range.
func ResolveLogVolumeStep(startSec, endSec int64, step string) (string, int64, error) {
	if step == "" {
		span := endSec - startSec
		switch {
		case span <= 300:
			return "15s", 15, nil
		case span <= 1800:
			return "30s", 30, nil
		case span <= 7200:
			return "1m", 60, nil
		default:
			return "5m", 300, nil
		}
	}
	dur, err := time.ParseDuration(step)
	if err != nil || dur < time.Second || dur > 24*time.Hour {
		return "", 0, fmt.Errorf("invalid log volume step %q: must be between 1s and 24h", step)
	}
	return dur.String(), int64(dur.Seconds()), nil
}

// GetLogVolumeWithPods computes log volume using explicit pod names when resolved, falling back to service matching.
func (c *Client) GetLogVolumeWithPods(ctx context.Context, namespace, service string, pods []string, startSec, endSec int64, step string) ([]models.LogVolumeBucket, error) {
	resolvedStep, _, err := ResolveLogVolumeStep(startSec, endSec, step)
	if err != nil {
		return nil, err
	}
	step = resolvedStep

	var baseSelector string
	if len(pods) > 0 {
		baseSelector = BuildLogQLForPods(namespace, pods, "")
	} else {
		baseSelector = BuildLogQL(namespace, service, "")
	}
	totalLogQL := fmt.Sprintf("sum(count_over_time(%s[%s]))", baseSelector, step)
	errorLogQL := fmt.Sprintf("sum(count_over_time(%s |~ \"(?i)(error|fatal|panic|exception)\" [%s]))", baseSelector, step)

	startStr := fmt.Sprintf("%d000000000", startSec)
	endStr := fmt.Sprintf("%d000000000", endSec)

	queryMatrix := func(query string) (map[int64]int64, error) {
		params := url.Values{}
		params.Set("query", query)
		params.Set("start", startStr)
		params.Set("end", endStr)
		params.Set("step", step)

		u := fmt.Sprintf("%s/loki/api/v1/query_range?%s", c.baseURL, params.Encode())
		matrixResp, err := httpclient.GetJSON[lokiMatrixResponse](ctx, c.client, u, "Loki query_range")
		if err != nil {
			return nil, err
		}
		if matrixResp.Status != "" && matrixResp.Status != "success" {
			return nil, fmt.Errorf("loki query_range failed (%s): %s", matrixResp.Status, matrixResp.Error)
		}
		counts := make(map[int64]int64)
		for _, s := range matrixResp.Data.Result {
			for _, pt := range s.Values {
				if len(pt) >= 2 {
					ts := int64(0)
					switch v := pt[0].(type) {
					case float64:
						ts = int64(v)
					case string:
						ts, _ = strconv.ParseInt(v, 10, 64)
					}
					cnt := int64(0)
					switch v := pt[1].(type) {
					case float64:
						cnt = int64(v)
					case string:
						cnt, _ = strconv.ParseInt(v, 10, 64)
					}
					if ts > 0 {
						counts[ts] += cnt
					}
				}
			}
		}
		return counts, nil
	}

	totalCounts, err := queryMatrix(totalLogQL)
	if err != nil {
		return nil, fmt.Errorf("query total log volume: %w", err)
	}
	errorCounts, err := queryMatrix(errorLogQL)
	if err != nil {
		return nil, fmt.Errorf("query error log volume: %w", err)
	}

	var timestamps []int64
	for ts := range totalCounts {
		timestamps = append(timestamps, ts)
	}
	slices.Sort(timestamps)

	buckets := make([]models.LogVolumeBucket, len(timestamps))
	for i, ts := range timestamps {
		buckets[i] = models.LogVolumeBucket{
			Timestamp: ts,
			Total:     totalCounts[ts],
			Errors:    errorCounts[ts],
		}
	}
	return buckets, nil
}
