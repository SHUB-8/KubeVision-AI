package api

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/kubevision/backend/internal/cache"
	"github.com/kubevision/backend/internal/clients/k8s"
	"github.com/kubevision/backend/internal/clients/loki"
	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/internal/clients/tempo"
	"github.com/kubevision/backend/internal/services"
	"github.com/kubevision/backend/internal/storage"
	"github.com/kubevision/backend/models"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type Handlers struct {
	store              *storage.Store
	defaultNamespace   string
	observedNamespaces []string
	dynamicNamespaces  bool
	k8sClient          k8s.Inventory
	promClient         prometheus.MetricsReader
	lokiClient         *loki.Client
	tempoClient        tempo.TraceReader
	topologySvc        *services.TopologyService
	baseliner          *services.Baseliner
	detector           *services.Detector
	langCatalog        *services.LanguageCatalog
	responseCache      *cache.TTLSingleflight[[]byte]
	healthCache        *cache.TTLSingleflight[models.HealthResponse]
}

func isNilInterface(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map, reflect.Func:
		return rv.IsNil()
	default:
		return false
	}
}

func NewHandlers(store *storage.Store, k8sClient k8s.Inventory, promClient prometheus.MetricsReader,
	lokiClient *loki.Client, tempoClient tempo.TraceReader, defaultNamespace string, observedNamespaces []string, dynamicNamespaces bool) *Handlers {
	if isNilInterface(k8sClient) {
		k8sClient = nil
	}
	if isNilInterface(promClient) {
		promClient = nil
	}
	if isNilInterface(tempoClient) {
		tempoClient = nil
	}
	return &Handlers{
		store:              store,
		defaultNamespace:   defaultNamespace,
		observedNamespaces: append([]string(nil), observedNamespaces...),
		dynamicNamespaces:  dynamicNamespaces,
		k8sClient:          k8sClient,
		promClient:         promClient,
		lokiClient:         lokiClient,
		tempoClient:        tempoClient,
		topologySvc:        services.NewTopologyService(k8sClient, promClient),
		baseliner:          services.NewBaseliner(store, promClient),
		detector:           services.NewDetector(store, k8sClient, promClient),
		langCatalog:        services.NewLanguageCatalog(promClient, tempoClient),
		responseCache:      newResponseCache(),
	}
}

func newResponseCache() *cache.TTLSingleflight[[]byte] {
	return cache.NewTTLSingleflight[[]byte](cache.Options[[]byte]{
		MaxEntries: maxResponseCacheEntries,
	})
}

func (h *Handlers) ensureResponseCache() *cache.TTLSingleflight[[]byte] {
	if h.responseCache == nil {
		h.responseCache = newResponseCache()
	}
	return h.responseCache
}

// StartBaselineAutoRecalc keeps baselines fresh without manual triggers.
// Baselines only exist after a calculation, so after every backend restart
// each Baselines view is empty until something recalculates. Recalculates
// the observed namespaces across the windows the UI queries, immediately and
// then on every tick.
func (h *Handlers) StartBaselineAutoRecalc(ctx context.Context, interval time.Duration) {
	windows := []string{"5m", "15m", "1h"}
	var running atomic.Bool
	recalc := func() {
		if !running.CompareAndSwap(false, true) {
			return
		}
		defer running.Store(false)
		namespaces := h.activeNamespaces(ctx)
		for _, ns := range namespaces {
			nsCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
			for _, w := range windows {
				if err := h.baseliner.CalculateBaselines(nsCtx, ns, w); err != nil {
					slog.Warn("baseline auto-recalc failed", "namespace", ns, "window", w, "error", err)
				}
			}
			cancel()
		}
	}
	go func() {
		recalc()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				recalc()
			}
		}
	}()
}

// StartDetector runs the Go Hub statistical detector periodically across all
// observed namespaces using the latest persisted threshold settings.
func (h *Handlers) StartDetector(ctx context.Context, interval time.Duration) {
	if h.detector == nil || h.store == nil {
		return
	}
	var running atomic.Bool
	scan := func() {
		if !running.CompareAndSwap(false, true) {
			return
		}
		defer running.Store(false)
		thresholds := h.currentThresholds()
		for _, ns := range h.activeNamespaces(ctx) {
			scanCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			if _, err := h.detector.ScanNamespace(scanCtx, ns, models.DefaultWindow, thresholds); err != nil {
				slog.Warn("statistical detector scan failed", "namespace", ns, "error", err)
			}
			cancel()
		}
	}
	go func() {
		scan()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				scan()
			}
		}
	}()
}

// cachedResponseEntry is the short-lived body cache for the two heaviest
// dashboard endpoints. TTL below one auto-refresh (15s) so data is at most a
// few seconds stale; the point is making multi-tab loads, tab switches and
const maxResponseCacheEntries = 128

// respondInternalError logs the underlying cause with request context and
// returns a generic body so upstream URLs and dependency details never reach
// the client.
func respondInternalError(c *gin.Context, operation string, err error) {
	slog.Error("request failed", "operation", operation, "method", c.Request.Method, "path", c.Request.URL.Path, "error", err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
}

// serveCachedJSON serves the cached body for key when fresh; otherwise
// computes it (coalescing concurrent misses), caches the marshalled body, and serves that.
func (h *Handlers) serveCachedJSON(c *gin.Context, key string, ttl time.Duration, compute func() (any, error)) {
	body, err := h.ensureResponseCache().GetOrLoad(c.Request.Context(), key, ttl, func(context.Context) ([]byte, error) {
		payload, err := compute()
		if err != nil {
			return nil, err
		}
		return json.Marshal(payload)
	})
	if err != nil {
		respondInternalError(c, "cached response", err)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}

func (h *Handlers) namespaceAllowed(namespace string) bool {
	if h.dynamicNamespaces || len(h.observedNamespaces) == 0 {
		return true
	}
	return containsNamespace(h.observedNamespaces, namespace)
}

func (h *Handlers) requestNamespace(c *gin.Context) (string, bool) {
	namespace := c.DefaultQuery("namespace", h.defaultNamespace)
	if !validNamespace(namespace) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "namespace must be a valid Kubernetes namespace name"})
		return "", false
	}
	if !h.namespaceAllowed(namespace) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "namespace is not in the configured observed namespace list"})
		return "", false
	}
	return namespace, true
}

type timeRangeQuery struct {
	Window   string
	StartSec int64
	EndSec   int64
	EvalSec  int64
	IsCustom bool
	CacheKey string
}

const maxCustomRangeSeconds = int64(30 * 24 * 3600)

func (h *Handlers) requestTimeRange(c *gin.Context) (timeRangeQuery, bool) {
	rawStart := strings.TrimSpace(c.Query("start"))
	rawEnd := strings.TrimSpace(c.Query("end"))
	if rawStart != "" || rawEnd != "" {
		if rawStart == "" || rawEnd == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "both start and end Unix-second timestamps must be provided together"})
			return timeRangeQuery{}, false
		}
		startSec, err1 := strconv.ParseInt(rawStart, 10, 64)
		endSec, err2 := strconv.ParseInt(rawEnd, 10, 64)
		if err1 != nil || err2 != nil || startSec <= 0 || endSec <= startSec {
			c.JSON(http.StatusBadRequest, gin.H{"error": "start and end must be valid increasing Unix-second timestamps"})
			return timeRangeQuery{}, false
		}
		span := endSec - startSec
		if span > maxCustomRangeSeconds {
			c.JSON(http.StatusBadRequest, gin.H{"error": "custom time range must not exceed 30 days"})
			return timeRangeQuery{}, false
		}
		promWindow := fmt.Sprintf("%ds", max(60, span))
		return timeRangeQuery{
			Window:   promWindow,
			StartSec: startSec,
			EndSec:   endSec,
			EvalSec:  endSec,
			IsCustom: true,
			CacheKey: fmt.Sprintf("%d:%d", startSec, endSec),
		}, true
	}

	window, ok := h.requestWindow(c)
	if !ok {
		return timeRangeQuery{}, false
	}
	now := time.Now().Unix()
	durSec := int64(300)
	if parsed, err := parsePrometheusWindowSeconds(window); err == nil && parsed > 0 {
		durSec = parsed
	}
	return timeRangeQuery{
		Window:   window,
		StartSec: now - durSec,
		EndSec:   now,
		EvalSec:  0,
		IsCustom: false,
		CacheKey: window,
	}, true
}

func parsePrometheusWindowSeconds(window string) (int64, error) {
	if d, err := time.ParseDuration(window); err == nil {
		return max(1, int64(d.Seconds())), nil
	}
	if nStr, ok := strings.CutSuffix(window, "d"); ok {
		if n, err := strconv.ParseInt(nStr, 10, 64); err == nil && n > 0 {
			return n * 24 * 3600, nil
		}
	}
	if nStr, ok := strings.CutSuffix(window, "w"); ok {
		if n, err := strconv.ParseInt(nStr, 10, 64); err == nil && n > 0 {
			return n * 7 * 24 * 3600, nil
		}
	}
	return 0, fmt.Errorf("unsupported window %q", window)
}

func (h *Handlers) requestWindow(c *gin.Context) (string, bool) {
	window := c.DefaultQuery("window", models.DefaultWindow)
	if !validWindow(window) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "window must be a Prometheus duration such as 5m, 1h, or 1d"})
		return "", false
	}
	return window, true
}

func containsNamespace(namespaces []string, target string) bool {
	for _, namespace := range namespaces {
		if namespace == target {
			return true
		}
	}
	return false
}

const healthProbeCacheTTL = 5 * time.Second

func (h *Handlers) ensureHealthCache() *cache.TTLSingleflight[models.HealthResponse] {
	if h.healthCache == nil {
		h.healthCache = cache.NewTTLSingleflight[models.HealthResponse](cache.Options[models.HealthResponse]{
			MaxEntries:      1,
			DetachedTimeout: 5 * time.Second,
		})
	}
	return h.healthCache
}

func (h *Handlers) probeHealth(ctx context.Context) models.HealthResponse {
	health := models.HealthResponse{Status: "ok"}

	if h.promClient != nil {
		if _, err := h.promClient.Query(ctx, "up"); err != nil {
			slog.Warn("dependency health probe failed", "component", "prometheus", "error", err)
			health.Prometheus = "error"
			health.Status = "degraded"
		} else {
			health.Prometheus = "ok"
		}
	} else {
		health.Prometheus = "not connected"
	}

	if h.lokiClient != nil {
		if err := h.lokiClient.Health(ctx); err != nil {
			slog.Warn("dependency health probe failed", "component", "loki", "error", err)
			health.Loki = "error"
			health.Status = "degraded"
		} else {
			health.Loki = "ok"
		}
	} else {
		health.Loki = "not connected"
	}

	if h.tempoClient != nil {
		if err := h.tempoClient.Health(ctx); err != nil {
			slog.Warn("dependency health probe failed", "component", "tempo", "error", err)
			health.Tempo = "error"
			health.Status = "degraded"
		} else {
			health.Tempo = "ok"
		}
	} else {
		health.Tempo = "not connected"
	}

	if h.k8sClient != nil {
		info, err := h.k8sClient.GetClusterInfo(ctx)
		if err != nil {
			slog.Warn("dependency health probe failed", "component", "k8s", "error", err)
			health.K8s = "error"
			health.Status = "degraded"
		} else {
			health.K8s = info.Name + " " + info.Version
		}
	} else {
		health.K8s = "not connected"
	}

	return health
}

func (h *Handlers) GetHealth(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	health, err := h.ensureHealthCache().GetOrLoad(ctx, "health", healthProbeCacheTTL, func(probeCtx context.Context) (models.HealthResponse, error) {
		return h.probeHealth(probeCtx), nil
	})
	if err != nil {
		respondInternalError(c, "probe health", err)
		return
	}

	statusCode := http.StatusOK
	if c.Query("probe") == "readiness" && health.Status != "ok" {
		statusCode = http.StatusServiceUnavailable
	}
	c.JSON(statusCode, health)
}

func (h *Handlers) GetTopology(c *gin.Context) {
	namespace, ok := h.requestNamespace(c)
	if !ok {
		return
	}
	tr, ok := h.requestTimeRange(c)
	if !ok {
		return
	}

	if h.k8sClient == nil {
		c.JSON(http.StatusOK, models.Topology{Nodes: []models.Node{}, Edges: []models.Edge{}})
		return
	}

	h.langCatalog.WarmAsync()

	h.serveCachedJSON(c, "topology:"+namespace+":"+tr.CacheKey, 5*time.Second, func() (any, error) {
		ctx := prometheus.WithEvalTime(c.Request.Context(), tr.EvalSec)
		topology, err := h.topologySvc.GetTopology(ctx, namespace, tr.Window)
		if err != nil {
			return nil, err
		}
		services.AttachNodeLanguages(topology, h.langCatalog.ForNamespace(c.Request.Context(), namespace))
		return topology, nil
	})
}
