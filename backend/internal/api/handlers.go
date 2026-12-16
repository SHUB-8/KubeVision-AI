package api

import (
	"context"
	"encoding/json"
	"github.com/gin-gonic/gin"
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
	"sync"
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
}

func isNilInterface(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Slice, reflect.Map, reflect.Func:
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
	}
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
// the double-fired first fetches free, not replacing live refreshes.
type cachedResponseEntry struct {
	body    []byte
	expires time.Time
}

const maxResponseCacheEntries = 128

type responseFlight struct {
	wg   sync.WaitGroup
	body []byte
	err  error
}

type ttlResponseCache struct {
	mu      sync.Mutex
	entries map[string]cachedResponseEntry
	flights map[string]*responseFlight
}

func (c *ttlResponseCache) get(key string) ([]byte, bool) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if !now.Before(e.expires) {
		delete(c.entries, key)
		return nil, false
	}
	return e.body, true
}

func (c *ttlResponseCache) set(key string, body []byte, ttl time.Duration) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]cachedResponseEntry)
	}
	for k, e := range c.entries {
		if !now.Before(e.expires) {
			delete(c.entries, k)
		}
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= maxResponseCacheEntries {
		var oldestKey string
		var oldestExp time.Time
		for k, e := range c.entries {
			if oldestKey == "" || e.expires.Before(oldestExp) {
				oldestKey = k
				oldestExp = e.expires
			}
		}
		if oldestKey != "" {
			delete(c.entries, oldestKey)
		}
	}
	c.entries[key] = cachedResponseEntry{body: body, expires: now.Add(ttl)}
}

func (c *ttlResponseCache) getOrCompute(key string, ttl time.Duration, compute func() ([]byte, error)) ([]byte, error) {
	if body, ok := c.get(key); ok {
		return body, nil
	}

	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]cachedResponseEntry)
	}
	if e, ok := c.entries[key]; ok && time.Now().Before(e.expires) {
		c.mu.Unlock()
		return e.body, nil
	}
	if c.flights == nil {
		c.flights = make(map[string]*responseFlight)
	}
	if fl, inFlight := c.flights[key]; inFlight {
		c.mu.Unlock()
		fl.wg.Wait()
		return fl.body, fl.err
	}
	fl := &responseFlight{}
	fl.wg.Add(1)
	c.flights[key] = fl
	c.mu.Unlock()

	body, err := compute()
	if err == nil {
		c.set(key, body, ttl)
	}

	c.mu.Lock()
	fl.body = body
	fl.err = err
	delete(c.flights, key)
	c.mu.Unlock()
	fl.wg.Done()
	return body, err
}

var responseCache = &ttlResponseCache{
	entries: make(map[string]cachedResponseEntry),
	flights: make(map[string]*responseFlight),
}

// serveCachedJSON serves the cached body for key when fresh; otherwise
// computes it (coalescing concurrent misses), caches the marshalled body, and serves that.
func serveCachedJSON(c *gin.Context, key string, ttl time.Duration, compute func() (any, error)) {
	body, err := responseCache.getOrCompute(key, ttl, func() ([]byte, error) {
		payload, err := compute()
		if err != nil {
			return nil, err
		}
		return json.Marshal(payload)
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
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

func (h *Handlers) GetHealth(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	health := models.HealthResponse{Status: "ok"}

	if h.promClient != nil {
		if _, err := h.promClient.Query(ctx, "up"); err != nil {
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
			health.Loki = "error: " + err.Error()
			health.Status = "degraded"
		} else {
			health.Loki = "ok"
		}
	} else {
		health.Loki = "not connected"
	}

	if h.tempoClient != nil {
		if err := h.tempoClient.Health(ctx); err != nil {
			health.Tempo = "error: " + err.Error()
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
			health.K8s = "error: " + err.Error()
			health.Status = "degraded"
		} else {
			health.K8s = info.Name + " " + info.Version
		}
	} else {
		health.K8s = "not connected"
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
	window, ok := h.requestWindow(c)
	if !ok {
		return
	}

	if h.k8sClient == nil {
		c.JSON(http.StatusOK, models.Topology{Nodes: []models.Node{}, Edges: []models.Edge{}})
		return
	}

	h.langCatalog.WarmAsync()

	serveCachedJSON(c, "topology:"+namespace+":"+window, 5*time.Second, func() (any, error) {
		topology, err := h.topologySvc.GetTopology(c.Request.Context(), namespace, window)
		if err != nil {
			return nil, err
		}
		services.AttachNodeLanguages(topology, h.langCatalog.ForNamespace(c.Request.Context(), namespace))
		return topology, nil
	})
}
