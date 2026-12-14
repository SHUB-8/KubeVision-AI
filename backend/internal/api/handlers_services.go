package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/kubevision/backend/internal/clients/k8s"
	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/internal/services"
	"github.com/kubevision/backend/models"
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

	h.langCatalog.WarmAsync()

	serveCachedJSON(c, "services:"+namespace+":"+window, 5*time.Second, func() (any, error) {
		reqCtx := c.Request.Context()
		inv, err := h.k8sClient.GetNamespaceInventory(reqCtx, namespace)
		if err != nil {
			return nil, err
		}

		serviceMap := make(map[string]*models.Service)
		phaseCounts := make(map[string][3]int)
		for _, pod := range inv.Pods {
			svcName := k8s.PodWorkloadName(pod)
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

		if h.promClient != nil {
			knownServices := prometheus.BuildServiceLookup()
			for name := range serviceMap {
				prometheus.RegisterServiceLookupNames(knownServices, name)
			}
			for svcName := range inv.ServiceProtocols {
				prometheus.RegisterServiceLookupNames(knownServices, svcName)
			}
			snap, _ := h.promClient.FetchWorkloadRED(reqCtx, namespace, window, prometheus.WorkloadREDOptions{
				KnownServices: knownServices,
				Quantiles:     []string{"0.95"},
			})
			for name, w := range services.AggregateWorkloadRED(snap) {
				svc, ok := serviceMap[name]
				if !ok {
					continue
				}
				if w.Rate > 0 && w.RateSource != "" {
					setServiceRate(svc, w.Rate, w.RateSource)
				}
				if w.ErrorRate > 0 && w.ErrorRateSource != "" {
					svc.ErrorRate = w.ErrorRate
					svc.ErrorRateSource = w.ErrorRateSource
				}
				if p95 := w.Latency("0.95"); p95.Value > 0 && p95.Source != "" {
					setServiceLatency(svc, p95.Value, p95.Source)
				}
			}
		}

		if h.topologySvc != nil {
			if topo := h.cachedOrFetchTopology(reqCtx, namespace, window); topo != nil {
				enrichMissingServiceRatesFromTopology(serviceMap, topo.Edges)
			}
		}

		out := make([]models.Service, 0, len(serviceMap))
		for _, svc := range serviceMap {
			out = append(out, *svc)
		}
		return services.AttachServiceLanguages(out, h.langCatalog.ForNamespace(reqCtx, namespace)), nil
	})
}

func (h *Handlers) cachedOrFetchTopology(ctx context.Context, namespace, window string) *models.Topology {
	if body, ok := responseCache.get("topology:" + namespace + ":" + window); ok {
		var cachedTopo models.Topology
		if err := json.Unmarshal(body, &cachedTopo); err == nil {
			return &cachedTopo
		}
	}
	fetched, err := h.topologySvc.GetTopology(ctx, namespace, window)
	if err != nil {
		slog.Warn("service response topology enrichment failed", "namespace", namespace, "window", window, "error", err)
		return nil
	}
	return fetched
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
