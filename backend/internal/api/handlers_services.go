package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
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
	tr, ok := h.requestTimeRange(c)
	if !ok {
		return
	}

	if h.k8sClient == nil {
		c.JSON(http.StatusOK, []models.Service{})
		return
	}

	h.langCatalog.WarmAsync()

	h.serveCachedJSON(c, "services:"+namespace+":"+tr.CacheKey, 5*time.Second, func() (any, error) {
		reqCtx := prometheus.WithEvalTime(c.Request.Context(), tr.EvalSec)
		inv, err := h.k8sClient.GetNamespaceInventory(reqCtx, namespace)
		if err != nil {
			return nil, err
		}

		serviceMap := make(map[string]*models.Service)
		phaseCounts := make(map[string][3]int)
		for _, pod := range inv.Pods {
			// Completed Job and terminating pods should not count toward live service replicas or readiness.
			if pod.Status == "Succeeded" || pod.Status == "Terminating" {
				continue
			}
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
			if pod.Ready {
				svc.Ready++
			}
		}
		for name, counts := range phaseCounts {
			svc := serviceMap[name]
			svc.Status = deriveServiceStatus(counts[0], counts[1], counts[2], svc.Ready, svc.Replicas)
		}

		var (
			langMap map[string]string
			snap    prometheus.WorkloadREDSnapshot
			promErr error
			wg      sync.WaitGroup
		)
		wg.Go(func() {
			langMap = h.langCatalog.ForNamespace(reqCtx, namespace)
		})

		if h.promClient != nil {
			knownServices := prometheus.BuildServiceLookup()
			for name := range serviceMap {
				prometheus.RegisterServiceLookupNames(knownServices, name)
			}
			for svcName := range inv.ServiceProtocols {
				prometheus.RegisterServiceLookupNames(knownServices, svcName)
			}
			snap, promErr = h.promClient.FetchWorkloadRED(reqCtx, namespace, tr.Window, prometheus.WorkloadREDOptions{
				KnownServices: knownServices,
				Quantiles:     []string{"0.95"},
			})
			if promErr != nil {
				slog.Warn("service RED telemetry failed", "namespace", namespace, "window", tr.Window, "error", promErr)
			}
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
		wg.Wait()

		needsTopologyEnrichment := false
		for _, svc := range serviceMap {
			if svc.Rate == 0 {
				needsTopologyEnrichment = true
				break
			}
		}
		if needsTopologyEnrichment && h.topologySvc != nil {
			if topo := h.cachedOrFetchTopology(reqCtx, namespace, tr.Window, tr.CacheKey); topo != nil {
				enrichMissingServiceRatesFromTopology(serviceMap, topo.Edges)
			}
		}

		out := make([]models.Service, 0, len(serviceMap))
		for _, svc := range serviceMap {
			out = append(out, *svc)
		}
		return services.AttachServiceLanguages(out, langMap), nil
	})
}

func (h *Handlers) cachedOrFetchTopology(ctx context.Context, namespace, window, cacheKey string) *models.Topology {
	key := "topology:" + namespace + ":" + cacheKey
	body, err := h.ensureResponseCache().GetOrLoad(ctx, key, 5*time.Second, func(loadCtx context.Context) ([]byte, error) {
		fetched, err := h.topologySvc.GetTopology(loadCtx, namespace, window)
		if err != nil {
			return nil, err
		}
		return json.Marshal(fetched)
	})
	if err != nil {
		slog.Warn("service response topology enrichment failed", "namespace", namespace, "window", window, "error", err)
		return nil
	}
	var cachedTopo models.Topology
	if err := json.Unmarshal(body, &cachedTopo); err != nil {
		return nil
	}
	return &cachedTopo
}

// GetServiceMetrics returns on-demand Prometheus RED time-series, latency heatmap
// buckets, and live AppsV1 Deployment rollout markers for a single service.
func (h *Handlers) GetServiceMetrics(c *gin.Context) {
	serviceName := c.Param("name")
	if !validServiceName(serviceName) {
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
	stepSec := prometheus.ResolveServiceSeriesStep(tr.StartSec, tr.EndSec)
	cacheKey := "svcmetrics:" + namespace + ":" + serviceName + ":" + tr.CacheKey

	h.serveCachedJSON(c, cacheKey, 5*time.Second, func() (any, error) {
		ctx := c.Request.Context()
		var (
			tsData       prometheus.ServiceTimeSeriesData
			tsErr        error
			markers      []models.DeploymentRollout
			markersErr   error
			markersAvail bool
			wg           sync.WaitGroup
		)
		if h.promClient != nil {
			wg.Go(func() {
				tsData, tsErr = h.promClient.FetchServiceTimeSeries(ctx, namespace, serviceName, tr.StartSec, tr.EndSec, stepSec)
			})
		}
		if h.k8sClient != nil {
			wg.Go(func() {
				markers, markersErr = h.k8sClient.GetDeploymentRollouts(ctx, namespace, serviceName)
			})
		}
		wg.Wait()

		if markersErr == nil && h.k8sClient != nil {
			markersAvail = true
		} else if markersErr != nil {
			slog.Warn("deployment rollout lookup failed", "namespace", namespace, "service", serviceName, "error", markersErr)
		}
		if markers == nil {
			markers = []models.DeploymentRollout{}
		}
		if tsData.Points == nil {
			tsData.Points = []models.ServiceMetricsPoint{}
		}
		var metricsErr string
		if tsErr != nil {
			slog.Warn("service time-series failed", "namespace", namespace, "service", serviceName, "error", tsErr)
			metricsErr = "upstream metrics query failed"
		}
		return models.ServiceTimeSeries{
			Service:          serviceName,
			Namespace:        namespace,
			Window:           tr.Window,
			StartSec:         tr.StartSec,
			EndSec:           tr.EndSec,
			StepSec:          stepSec,
			Points:           tsData.Points,
			Heatmap:          tsData.Heatmap,
			Markers:          markers,
			MarkersAvailable: markersAvail,
			MetricsError:     metricsErr,
		}, nil
	})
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
	missing := make(map[string]bool)
	for name, svc := range serviceMap {
		if svc.Rate == 0 {
			missing[name] = true
		}
	}
	if len(missing) == 0 {
		return
	}

	inboundSum := make(map[string]float64)
	inboundSrc := make(map[string]string)
	outboundSum := make(map[string]float64)
	outboundSrc := make(map[string]string)

	for _, edge := range edges {
		if edge.Rate <= 0 || edge.RateSource == "" {
			continue
		}
		if missing[edge.Target] {
			inboundSum[edge.Target] += edge.Rate
			inboundSrc[edge.Target] = weakerRateSource(inboundSrc[edge.Target], edge.RateSource)
		}
		if missing[edge.Source] {
			outboundSum[edge.Source] += edge.Rate
			outboundSrc[edge.Source] = weakerRateSource(outboundSrc[edge.Source], edge.RateSource)
		}
	}

	for name := range missing {
		svc := serviceMap[name]
		if inboundSum[name] > 0 {
			setServiceRate(svc, inboundSum[name], inboundSrc[name])
		} else if outboundSum[name] > 0 {
			setServiceRate(svc, outboundSum[name], outboundSrc[name])
		}
	}
}

func weakerRateSource(a, b string) string {
	rank := func(s string) int {
		switch s {
		case models.SourceMetrics:
			return 1
		case models.SourceClientObserved:
			return 2
		case models.SourceTraces:
			return 3
		case models.SourceEstimated:
			return 4
		default:
			return 0
		}
	}
	if a == "" {
		return b
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

func deriveServiceStatus(running, pending, failed int, ready, replicas int32) string {
	switch {
	case failed > 0:
		return "Failed"
	case pending > 0 && running == 0:
		return "Pending"
	case pending > 0 || ready < replicas:
		return "Degraded"
	case running > 0:
		return "Running"
	default:
		return "Unknown"
	}
}
