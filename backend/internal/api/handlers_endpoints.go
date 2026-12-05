package api

import (
	"encoding/json"
	"github.com/gin-gonic/gin"
	prometheus "github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/models"
	"log/slog"
	"net/http"
	"strings"
)

func (h *Handlers) GetServiceEndpoints(c *gin.Context) {
	name := c.Param("name")
	if !validServiceName(name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "service name must be a valid Kubernetes name"})
		return
	}
	namespace, ok := h.requestNamespace(c)
	if !ok {
		return
	}
	window, ok := h.requestWindow(c)
	if !ok {
		return
	}

	endpointMap := make(map[string]*models.Endpoint)
	getEndpoint := func(r metricEntry) *models.Endpoint {
		// HTTP endpoints are keyed by route+verb; gRPC methods carry
		// rpc_method ("/pkg.Service/Method"); datastore operations carry
		// db_operation_name ("GET", "SET", "CLIENT", ...).
		path := r.Metric["http_route"]
		method := r.Metric["http_request_method"]
		if path == "" {
			path = r.Metric["rpc_method"]
		}
		if method == "" {
			method = "RPC"
		}
		if op := r.Metric["db_operation_name"]; op != "" {
			path = op
			method = "DB"
		}
		// Non-Go gRPC clients export the semconv placeholder method.
		if path == "_OTHER" {
			path = "(method not captured)"
		}
		key := path + ":" + method
		ep, exists := endpointMap[key]
		if !exists {
			ep = &models.Endpoint{Service: name, Path: path, Method: method}
			endpointMap[key] = ep
		}
		return ep
	}

	var knownServices map[string]string
	if h.k8sClient != nil {
		if svcProtocols, err := h.k8sClient.GetServicePortProtocols(c.Request.Context(), namespace); err == nil {
			names := make([]string, 0, len(svcProtocols)+1)
			for k := range svcProtocols {
				names = append(names, k)
			}
			names = append(names, name)
			knownServices = prometheus.BuildServiceLookup(names...)
		}
	}

	if h.promClient != nil {
		reqCtx := c.Request.Context()
		quantiles := []struct {
			q     string
			get   func(ep *models.Endpoint) float64
			field func(ep *models.Endpoint, v float64)
		}{
			{"0.5", func(ep *models.Endpoint) float64 { return ep.LatencyP50 }, func(ep *models.Endpoint, v float64) { ep.LatencyP50 = v }},
			{"0.95", func(ep *models.Endpoint) float64 { return ep.LatencyP95 }, func(ep *models.Endpoint, v float64) { ep.LatencyP95 = v }},
			{"0.99", func(ep *models.Endpoint) float64 { return ep.LatencyP99 }, func(ep *models.Endpoint, v float64) { ep.LatencyP99 = v }},
		}

		// Execute all independent PromQL queries concurrently:
		// 0..5 = rates & errors (HTTP, RPC, DB); 6..14 = 3 quantiles x (HTTP, RPC, DB).
		queries := make([]func() (json.RawMessage, error), 0, 6+len(quantiles)*3)
		queries = append(queries,
			func() (json.RawMessage, error) { return h.promClient.GetEndpointMetrics(reqCtx, namespace, name, window) },
			func() (json.RawMessage, error) {
				return h.promClient.GetEndpointRPCMetrics(reqCtx, namespace, name, window, knownServices)
			},
			func() (json.RawMessage, error) { return h.promClient.GetEndpointErrors(reqCtx, namespace, name, window) },
			func() (json.RawMessage, error) {
				return h.promClient.GetEndpointRPCErrors(reqCtx, namespace, name, window, knownServices)
			},
			func() (json.RawMessage, error) { return h.promClient.GetEndpointDBMetrics(reqCtx, namespace, name, window) },
			func() (json.RawMessage, error) { return h.promClient.GetEndpointDBErrors(reqCtx, namespace, name, window) },
		)
		for _, q := range quantiles {
			qVal := q.q
			queries = append(queries,
				func() (json.RawMessage, error) {
					return h.promClient.GetEndpointLatency(reqCtx, namespace, name, window, qVal)
				},
				func() (json.RawMessage, error) {
					return h.promClient.GetEndpointRPCLatency(reqCtx, namespace, name, window, qVal)
				},
				func() (json.RawMessage, error) {
					return h.promClient.GetEndpointDBLatency(reqCtx, namespace, name, window, qVal)
				},
			)
		}
		results := prometheus.FetchParallel(queries...)

		// 1. HTTP request rate
		for _, r := range parseMetricEntries(results[0]) {
			ep := getEndpoint(r)
			ep.Rate += entryValue(r)
			if ep.Rate > 0 {
				ep.RateSource = models.SourceMetrics
			}
		}
		// 2. gRPC call rate
		for _, r := range parseMetricEntries(results[1]) {
			ep := getEndpoint(r)
			ep.Rate += entryValue(r)
			if ep.Rate > 0 {
				ep.RateSource = models.SourceMetrics
			}
		}
		// 3. Error rates (HTTP & RPC)
		for _, r := range parseMetricEntries(results[2]) {
			ep := getEndpoint(r)
			ep.ErrorRate = entryValue(r)
			ep.ErrorRateSource = models.SourceMetrics
		}
		for _, r := range parseMetricEntries(results[3]) {
			ep := getEndpoint(r)
			ep.ErrorRate += entryValue(r)
			ep.ErrorRateSource = models.SourceMetrics
		}
		// 3b. Datastore operations (client-observed)
		for _, r := range parseMetricEntries(results[4]) {
			ep := getEndpoint(r)
			ep.Rate += entryValue(r)
			if ep.Rate > 0 {
				ep.RateSource = models.SourceClientObserved
			}
		}
		for _, r := range parseMetricEntries(results[5]) {
			ep := getEndpoint(r)
			if v := entryValue(r); v > 0 {
				ep.ErrorRate = v
				ep.ErrorRateSource = models.SourceClientObserved
			}
		}
		// 4. Latency quantiles
		for i, q := range quantiles {
			base := 6 + i*3
			for _, r := range parseMetricEntries(results[base]) {
				ep := getEndpoint(r)
				if v := entryValue(r); v > 0 {
					q.field(ep, v)
					ep.LatencySource = models.SourceMetrics
				}
			}
			for _, r := range parseMetricEntries(results[base+1]) {
				if resolved := prometheus.ResolveRPCTarget(name, r.Metric["rpc_method"], knownServices); !strings.EqualFold(resolved, name) {
					continue
				}
				ep := getEndpoint(r)
				if q.get(ep) == 0 {
					if v := entryValue(r); v > 0 {
						q.field(ep, v)
						ep.LatencySource = models.SourceMetrics
					}
				}
			}
			for _, r := range parseMetricEntries(results[base+2]) {
				ep := getEndpoint(r)
				if q.get(ep) == 0 {
					if v := entryValue(r); v > 0 {
						q.field(ep, v)
						ep.LatencySource = models.SourceClientObserved
					}
				}
			}
		}
	}

	// 5. Strict filter: drop any residual health check or trace export operations
	endpoints := make([]models.Endpoint, 0, len(endpointMap))
	for _, ep := range endpointMap {
		lowerPath := strings.ToLower(ep.Path)
		if strings.Contains(lowerPath, "health") || strings.Contains(lowerPath, "_healthz") || strings.Contains(lowerPath, "traceservice/export") {
			continue
		}
		endpoints = append(endpoints, *ep)
	}

	// 6. If no active traffic observed in window, dynamically query Kubernetes service ports
	if len(endpoints) == 0 && h.k8sClient != nil {
		if declared, err := h.k8sClient.GetDeclaredServiceEndpoints(c.Request.Context(), namespace, name); err == nil && len(declared) > 0 {
			endpoints = declared
		} else if err != nil {
			slog.Warn("endpoint response could not load Kubernetes Service ports", "namespace", namespace, "service", name, "error", err)
		}
	}

	c.JSON(http.StatusOK, endpoints)
}
