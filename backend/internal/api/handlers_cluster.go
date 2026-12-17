package api

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/kubevision/backend/internal/clients/k8s"
	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/internal/services"
	"github.com/kubevision/backend/models"
)

func (h *Handlers) GetClusterInfo(c *gin.Context) {
	if h.k8sClient == nil {
		c.JSON(http.StatusOK, models.ClusterInfo{Name: "unknown", Status: "k8s not connected"})
		return
	}

	info, err := h.k8sClient.GetClusterInfo(c.Request.Context())
	if err != nil {
		respondInternalError(c, "get cluster info", err)
		return
	}
	namespace, ok := h.requestNamespace(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if pods, err := h.k8sClient.GetPods(ctx, namespace); err == nil {
		info.Pods = pods
	} else {
		slog.Warn("cluster response could not load namespace pods", "namespace", namespace, "error", err)
	}

	if pvcs, err := h.k8sClient.GetPersistentVolumeClaims(ctx, namespace); err == nil {
		info.PVCs = pvcs
	} else {
		slog.Warn("cluster response could not load namespace PVCs", "namespace", namespace, "error", err)
	}

	if h.promClient != nil {
		var (
			podRes     prometheus.PodResources
			clusterRes prometheus.ClusterResources
			clusterErr error
			wg         sync.WaitGroup
		)
		if len(info.Pods) > 0 {
			wg.Go(func() {
				podRes, _ = h.promClient.FetchPodResources(ctx, namespace)
			})
		}
		wg.Go(func() {
			clusterRes, clusterErr = h.promClient.FetchClusterResources(ctx)
		})
		wg.Wait()

		for i := range info.Pods {
			podName := info.Pods[i].Name
			if val, ok := podRes.CPUUsage[podName]; ok {
				info.Pods[i].CPUUsageCores = val
			}
			if val, ok := podRes.MemoryUsage[podName]; ok {
				info.Pods[i].MemoryUsageBytes = val
			}
			if val, ok := podRes.CPULimits[podName]; ok {
				info.Pods[i].CPULimitCores = val
			}
			if val, ok := podRes.MemoryLimits[podName]; ok {
				info.Pods[i].MemoryLimitBytes = val
			}
		}
		if clusterErr == nil || clusterRes.CPUTotalCores > 0 || clusterRes.MemoryTotalBytes > 0 {
			info.CPUUsageCores = clusterRes.CPUUsageCores
			info.CPUTotalCores = clusterRes.CPUTotalCores
			info.MemoryUsageBytes = clusterRes.MemoryUsageBytes
			info.MemoryTotalBytes = clusterRes.MemoryTotalBytes
		}
	}

	c.JSON(http.StatusOK, info)
}

func (h *Handlers) GetNamespaces(c *gin.Context) {
	c.JSON(http.StatusOK, h.activeNamespaces(c.Request.Context()))
}

func (h *Handlers) activeNamespaces(ctx context.Context) []string {
	if !h.dynamicNamespaces && len(h.observedNamespaces) > 0 {
		return append([]string(nil), h.observedNamespaces...)
	}
	if h.k8sClient != nil {
		if list, err := h.k8sClient.GetNamespaces(ctx); err == nil {
			filtered := k8s.FilterUserNamespaces(list, h.defaultNamespace)
			if len(filtered) > 0 {
				slices.SortFunc(filtered, func(a, b string) int {
					if a == h.defaultNamespace {
						return -1
					}
					if b == h.defaultNamespace {
						return 1
					}
					return cmp.Compare(a, b)
				})
				return filtered
			}
		} else {
			slog.Warn("could not list cluster namespaces, falling back to configured defaults", "error", err)
		}
	}
	if len(h.observedNamespaces) > 0 {
		return append([]string(nil), h.observedNamespaces...)
	}
	return []string{h.defaultNamespace}
}

func (h *Handlers) GetBaselines(c *gin.Context) {
	service := c.Param("name")
	namespace, ok := h.requestNamespace(c)
	if !ok {
		return
	}
	window := c.Query("window")
	if !validServiceName(service) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "service name must be a valid Kubernetes name"})
		return
	}
	if window != "" && !validWindow(window) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "window must be a Prometheus duration"})
		return
	}
	baselines, err := h.baseliner.GetBaselines(namespace, service, window)
	if err != nil {
		respondInternalError(c, "list baselines", err)
		return
	}
	c.JSON(http.StatusOK, baselines)
}

func (h *Handlers) GetK8sEvents(c *gin.Context) {
	namespace, ok := h.requestNamespace(c)
	if !ok {
		return
	}
	limit := 100
	if raw := c.Query("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 500 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "limit must be between 1 and 500"})
			return
		}
		limit = parsed
	}
	var startSec, endSec int64
	rawStart := strings.TrimSpace(c.Query("start"))
	rawEnd := strings.TrimSpace(c.Query("end"))
	if rawStart != "" || rawEnd != "" {
		if rawStart == "" || rawEnd == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "both start and end Unix-second timestamps must be provided together"})
			return
		}
		var err1, err2 error
		startSec, err1 = strconv.ParseInt(rawStart, 10, 64)
		endSec, err2 = strconv.ParseInt(rawEnd, 10, 64)
		if err1 != nil || err2 != nil || startSec <= 0 || endSec <= startSec {
			c.JSON(http.StatusBadRequest, gin.H{"error": "start and end must be valid increasing Unix-second timestamps"})
			return
		}
	}

	events, err := h.store.ListK8sEvents(namespace, limit)
	if err != nil {
		respondInternalError(c, "list kubernetes events", err)
		return
	}
	if startSec > 0 && endSec > startSec {
		filtered := make([]models.KubernetesEvent, 0, len(events))
		for _, ev := range events {
			ts, parseErr := time.Parse(time.RFC3339, ev.LastObservedAt)
			if parseErr != nil {
				continue
			}
			sec := ts.Unix()
			if sec >= startSec && sec <= endSec {
				filtered = append(filtered, ev)
			}
		}
		events = filtered
	}
	c.JSON(http.StatusOK, events)
}

func (h *Handlers) RecalculateBaselines(c *gin.Context) {
	namespace, ok := h.requestNamespace(c)
	if !ok {
		return
	}
	window, ok := h.requestWindow(c)
	if !ok {
		return
	}
	force := c.Query("force") != "false"
	if err := h.baseliner.CalculateBaselinesWithOptions(c.Request.Context(), namespace, window, services.BaselineOptions{Force: force}); err != nil {
		respondInternalError(c, "recalculate baselines", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "message": "baselines recalculated"})
}
