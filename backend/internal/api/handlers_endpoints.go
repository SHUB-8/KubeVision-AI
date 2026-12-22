package api

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/models"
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
	tr, ok := h.requestTimeRange(c)
	if !ok {
		return
	}

	endpointMap := make(map[string]*models.Endpoint)
	ensureEndpoint := func(path, method string) *models.Endpoint {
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
	endpointForMetric := func(r prometheus.VectorResult) *models.Endpoint {
		if op := r.Metric["db_operation_name"]; op != "" {
			return ensureEndpoint(op, "DB")
		}
		path := r.Metric["http_route"]
		method := r.Metric["http_request_method"]
		if path == "" {
			path = r.Metric["rpc_method"]
		}
		if method == "" {
			method = "RPC"
		}
		return ensureEndpoint(path, method)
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
		ctx := prometheus.WithEvalTime(c.Request.Context(), tr.EvalSec)
		tel, promErr := h.promClient.FetchEndpointTelemetry(ctx, namespace, name, tr.Window, knownServices)
		if promErr != nil {
			slog.Warn("endpoint telemetry failed", "namespace", namespace, "service", name, "window", tr.Window, "error", promErr)
			c.Header("X-Telemetry-Warning", "metrics unavailable")
		}

		for _, r := range tel.HTTPRates {
			ep := endpointForMetric(r)
			ep.Rate += r.FloatValue()
			if ep.Rate > 0 {
				ep.RateSource = models.SourceMetrics
			}
		}
		for method, rate := range tel.RPCRates {
			ep := ensureEndpoint(method, "RPC")
			ep.Rate += rate
			if ep.Rate > 0 {
				ep.RateSource = models.SourceMetrics
			}
		}
		for _, r := range tel.HTTPErrors {
			if v, ok := r.TryFloatValue(); ok && v >= 0 {
				ep := endpointForMetric(r)
				ep.ErrorRate = v
				ep.ErrorRateSource = models.SourceMetrics
			}
		}
		for method, ratio := range tel.RPCErrors {
			ep := ensureEndpoint(method, "RPC")
			ep.ErrorRate += ratio
			ep.ErrorRateSource = models.SourceMetrics
		}
		for _, r := range tel.DBRates {
			ep := endpointForMetric(r)
			ep.Rate += r.FloatValue()
			if ep.Rate > 0 {
				ep.RateSource = models.SourceClientObserved
			}
		}
		for _, r := range tel.DBErrors {
			if v, ok := r.TryFloatValue(); ok && v > 0 {
				ep := endpointForMetric(r)
				ep.ErrorRate = v
				ep.ErrorRateSource = models.SourceClientObserved
			}
		}

		quantileAccessors := map[string]struct {
			get func(*models.Endpoint) float64
			set func(*models.Endpoint, float64)
		}{
			"0.5":  {func(ep *models.Endpoint) float64 { return ep.LatencyP50 }, func(ep *models.Endpoint, v float64) { ep.LatencyP50 = v }},
			"0.95": {func(ep *models.Endpoint) float64 { return ep.LatencyP95 }, func(ep *models.Endpoint, v float64) { ep.LatencyP95 = v }},
			"0.99": {func(ep *models.Endpoint) float64 { return ep.LatencyP99 }, func(ep *models.Endpoint, v float64) { ep.LatencyP99 = v }},
		}
		for _, qs := range tel.Quantiles {
			acc, ok := quantileAccessors[qs.Quantile]
			if !ok {
				continue
			}
			for _, r := range qs.HTTP {
				ep := endpointForMetric(r)
				if v := r.FloatValue(); v > 0 {
					acc.set(ep, v)
					ep.LatencySource = models.SourceMetrics
				}
			}
			for _, r := range qs.RPC {
				if resolved := prometheus.ResolveRPCTarget(name, r.Metric["rpc_method"], knownServices); !strings.EqualFold(resolved, name) {
					continue
				}
				ep := endpointForMetric(r)
				if acc.get(ep) == 0 {
					if v := r.FloatValue(); v > 0 {
						acc.set(ep, v)
						ep.LatencySource = models.SourceMetrics
					}
				}
			}
			for _, r := range qs.DB {
				ep := endpointForMetric(r)
				if acc.get(ep) == 0 {
					if v := r.FloatValue(); v > 0 {
						acc.set(ep, v)
						ep.LatencySource = models.SourceClientObserved
					}
				}
			}
		}
	}

	endpoints := make([]models.Endpoint, 0, len(endpointMap))
	for _, ep := range endpointMap {
		lowerPath := strings.ToLower(ep.Path)
		if strings.Contains(lowerPath, "health") || strings.Contains(lowerPath, "_healthz") || strings.Contains(lowerPath, "traceservice/export") {
			continue
		}
		endpoints = append(endpoints, *ep)
	}

	if len(endpoints) == 0 && h.k8sClient != nil {
		if declared, err := h.k8sClient.GetDeclaredServiceEndpoints(c.Request.Context(), namespace, name); err == nil && len(declared) > 0 {
			endpoints = declared
		} else if err != nil {
			slog.Warn("endpoint response could not load Kubernetes Service ports", "namespace", namespace, "service", name, "error", err)
		}
	}

	c.JSON(http.StatusOK, endpoints)
}
