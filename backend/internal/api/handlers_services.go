package api

import (
	"context"
	"encoding/json"
	"github.com/gin-gonic/gin"
	"github.com/kubevision/backend/internal/clients/k8s"
	prometheus "github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/models"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

func (h *Handlers) GetServices(c *gin.Context) {
	namespace, ok := h.requestNamespace(c)
	if !ok {
		return
	}
	window, ok := h.requestWindow(c)
	if !ok {
		return
	}

	if h.k8sClient == nil {
		c.JSON(http.StatusOK, []models.Service{})
		return
	}

	// Backfill the Tempo side of the language map on dashboard refreshes; the
	// warm-up throttles itself to one search per interval and runs in the
	// background so this request's latency never depends on it.
	if h.tempoClient != nil {
		warmCtx, cancelWarm := context.WithTimeout(context.Background(), 10*time.Second)
		go func() {
			defer cancelWarm()
			h.tempoClient.WarmServiceLanguages(warmCtx)
		}()
	}

	serveCachedJSON(c, "services:"+namespace+":"+window, 5*time.Second, func() (any, error) {
		pods, err := h.k8sClient.GetPods(c.Request.Context(), namespace)
		if err != nil {
			return nil, err
		}

		serviceMap := make(map[string]*models.Service)
		// Per-service pod phase counts: [running, pending, failed]. Other phases
		// (Succeeded, Unknown) count toward none of them.
		phaseCounts := make(map[string][3]int)
		for _, pod := range pods {
			svcName := pod.WorkloadName
			if svcName == "" {
				svcName = k8s.ExtractServiceName(pod.Name)
			}
			counts := phaseCounts[svcName]
			switch pod.Status {
			case "Running":
				counts[0]++
			case "Pending":
				counts[1]++
			case "Failed":
				counts[2]++
			}
			phaseCounts[svcName] = counts
			if _, exists := serviceMap[svcName]; !exists {
				serviceMap[svcName] = &models.Service{
					Name:      svcName,
					Namespace: namespace,
					Labels:    make(map[string]string),
				}
			}
			svc := serviceMap[svcName]
			svc.Replicas++
			if pod.Status == "Running" {
				svc.Ready++
			}
		}
		for name, counts := range phaseCounts {
			serviceMap[name].Status = deriveServiceStatus(counts[0], counts[1], counts[2])
		}

		// Enrich the K8s inventory with RED metrics from OBI (via Prometheus).
		// All queries run CONCURRENTLY (they are independent) — sequential they
		// summed to seconds per request. A missing series (service with no traffic
		// in the window) just leaves the zero value; a Prometheus error degrades
		// the enrichment only.
		if h.promClient != nil {
			reqCtx := c.Request.Context()
			knownServices := prometheus.BuildServiceLookup()
			for name := range serviceMap {
				prometheus.RegisterServiceLookupNames(knownServices, name)
			}
			if svcProtocols, err := h.k8sClient.GetServicePortProtocols(reqCtx, namespace); err == nil {
				for svcName := range svcProtocols {
					prometheus.RegisterServiceLookupNames(knownServices, svcName)
				}
			}
			results := prometheus.FetchParallel(
				func() (json.RawMessage, error) { return h.promClient.GetServiceRates(reqCtx, namespace, window) },
				func() (json.RawMessage, error) { return h.promClient.GetServiceErrors(reqCtx, namespace, window) },
				func() (json.RawMessage, error) { return h.promClient.GetServiceRPCErrors(reqCtx, namespace, window) },
				func() (json.RawMessage, error) { return h.promClient.GetServiceLatency(reqCtx, namespace, window, "0.95") },
				func() (json.RawMessage, error) { return h.promClient.GetServiceRPCLatency(reqCtx, namespace, window, "0.95") },
				func() (json.RawMessage, error) {
					return h.promClient.GetClientLatencyByServer(reqCtx, namespace, window, "0.95")
				},
				func() (json.RawMessage, error) {
					return h.promClient.GetClientErrorsByServer(reqCtx, namespace, window, knownServices)
				},
			)
			for _, r := range parseMetricEntries(results[0]) {
				if svc, ok := serviceMap[prometheus.MetricServiceName(r.Metric)]; ok {
					val := entryValue(r)
					if svc.Rate > 0 && val < svc.Rate {
						continue
					}
					setServiceRate(svc, val, models.SourceMetrics)
				}
			}
			for _, r := range parseMetricEntries(results[1]) {
				if svc, ok := serviceMap[prometheus.MetricServiceName(r.Metric)]; ok {
					svc.ErrorRate = entryValue(r)
					svc.ErrorRateSource = models.SourceMetrics
				}
			}
			// gRPC services have no HTTP series; their error rate and latency come
			// from the rpc_server_call_* families.
			for _, r := range parseMetricEntries(results[2]) {
				if svc, ok := serviceMap[prometheus.MetricServiceName(r.Metric)]; ok {
					svc.ErrorRate += entryValue(r)
					svc.ErrorRateSource = models.SourceMetrics
				}
			}
			for _, r := range parseMetricEntries(results[3]) {
				if svc, ok := serviceMap[prometheus.MetricServiceName(r.Metric)]; ok {
					lat := entryValue(r)
					if svc.LatencyP95 > 0 && lat >= 10.0 && svc.LatencyP95 < 10.0 {
						continue
					}
					setServiceLatency(svc, lat, models.SourceMetrics)
				}
			}
			for _, r := range parseMetricEntries(results[4]) {
				if svc, ok := serviceMap[prometheus.MetricServiceName(r.Metric)]; ok {
					lat := entryValue(r)
					if svc.LatencyP95 > 0 && lat >= 10.0 && svc.LatencyP95 < 10.0 {
						continue
					}
					if svc.LatencyP95 == 0 || (svc.LatencyP95 >= 10.0 && lat < 10.0) {
						setServiceLatency(svc, lat, models.SourceMetrics)
					}
				}
			}
			// For polyglot services and datastores whose server-side series carry
			// no usable latency (HTTP-only uprobes; the db_server histogram's
			// persistent-connection mis-pairing), use the latency their CALLERS
			// observe (rpc_client_*/db_client_*/messaging_client_* families).
			for _, r := range parseMetricEntries(results[5]) {
				serverAddr := r.Metric["server_address"]
				if svc, ok := serviceMap[serverAddr]; ok && svc.LatencyP95 == 0 {
					setServiceLatency(svc, entryValue(r), models.SourceClientObserved)
				}
			}
			// Datastore error rate: fraction of caller-observed failed operations
			// (gRPC non-OK status, DB error_type) targeting the service. Only fills
			// services with no server-side error signal of their own.
			for _, r := range parseMetricEntries(results[6]) {
				serverAddr := r.Metric["server_address"]
				if svc, ok := serviceMap[serverAddr]; ok && svc.ErrorRate == 0 {
					if v := entryValue(r); v > 0 {
						svc.ErrorRate = v
						svc.ErrorRateSource = models.SourceClientObserved
					}
				}
			}
		}

		// Enrich services that have 0 inbound server metrics with their observed operational rates
		// (e.g. client workloads generating outbound requests or databases handling queries)
		if h.topologySvc != nil {
			var topo *models.Topology
			topoKey := "topology:" + namespace + ":" + window
			if body, ok := responseCache.get(topoKey); ok {
				var cachedTopo models.Topology
				if err := json.Unmarshal(body, &cachedTopo); err == nil {
					topo = &cachedTopo
				}
			}
			if topo == nil {
				if fetched, err := h.topologySvc.GetTopology(c.Request.Context(), namespace, window); err == nil {
					topo = fetched
				} else {
					slog.Warn("service response topology enrichment failed", "namespace", namespace, "window", window, "error", err)
				}
			}
			if topo != nil {
				enrichMissingServiceRatesFromTopology(serviceMap, topo.Edges)
			}
		}

		services := make([]models.Service, 0, len(serviceMap))
		for _, svc := range serviceMap {
			services = append(services, *svc)
		}
		return attachServiceLanguages(services, h.serviceLanguages(c.Request.Context(), namespace)), nil
	})
}

// attachServiceLanguages maps each service to whatever runtime language the
// eBPF collection (OBI) observed for it. No inference beyond the telemetry:
// when OBI reports nothing (service not traced yet, or language unknown),
// the field is simply left unset and the UI renders no language badge.
func attachServiceLanguages(services []models.Service, langs map[string]string) []models.Service {
	for i := range services {
		lang := strings.TrimSpace(langs[services[i].Name])
		if lang != "" {
			services[i].Language = lang
		}
	}
	return services
}

func setServiceRate(svc *models.Service, value float64, source string) {
	if value <= 0 || source == "" {
		svc.Rate = 0
		svc.RateSource = ""
		return
	}
	svc.Rate = value
	svc.RateSource = source
}

func setServiceLatency(svc *models.Service, value float64, source string) {
	if value <= 0 || source == "" {
		svc.LatencyP95 = 0
		svc.LatencySource = ""
		return
	}
	svc.LatencyP95 = value
	svc.LatencySource = source
}

func enrichMissingServiceRatesFromTopology(serviceMap map[string]*models.Service, edges []models.Edge) {
	for _, edge := range edges {
		if edge.Rate <= 0 || edge.RateSource == "" {
			continue
		}
		if target, ok := serviceMap[edge.Target]; ok && target.Rate == 0 {
			setServiceRate(target, edge.Rate, edge.RateSource)
		}
		if source, ok := serviceMap[edge.Source]; ok && source.Rate == 0 {
			setServiceRate(source, edge.Rate, edge.RateSource)
		}
	}
}

// deriveServiceStatus collapses per-pod phases into one service status.
// Precedence: any failure wins, then waiting pods, then partial availability.
// Succeeded and Unknown phases count as neither up nor down, so a service whose
// pods are all in those states reports Unknown rather than a healthy state.
func deriveServiceStatus(running, pending, failed int) string {
	switch {
	case failed > 0:
		return "Failed"
	case pending > 0 && running == 0:
		return "Pending"
	case pending > 0:
		return "Degraded"
	case running > 0:
		return "Running"
	default:
		return "Unknown"
	}
}
