package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/kubevision/backend/internal/clients/k8s"
	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/internal/storage"
	"github.com/kubevision/backend/models"
)

func TestServiceMetricProvenanceInvariant(t *testing.T) {
	services := map[string]*models.Service{
		"frontend":   {},
		"redis-cart": {},
		"no-source":  {},
	}

	setServiceRate(services["frontend"], 12.5, models.SourceMetrics)
	setServiceLatency(services["frontend"], 0.042, models.SourceMetrics)
	setServiceRate(services["no-source"], 8.0, "")
	setServiceLatency(services["no-source"], 0.2, "")
	if services["no-source"].Rate != 0 || services["no-source"].RateSource != "" {
		t.Errorf("unlabelled rate should be absent, got value=%v source=%q", services["no-source"].Rate, services["no-source"].RateSource)
	}
	if services["no-source"].LatencyP95 != 0 || services["no-source"].LatencySource != "" {
		t.Errorf("unlabelled latency should be absent, got value=%v source=%q", services["no-source"].LatencyP95, services["no-source"].LatencySource)
	}

	enrichMissingServiceRatesFromTopology(services, []models.Edge{
		{Source: "frontend", Target: "redis-cart", Rate: 4.0, RateSource: models.SourceEstimated},
		{Source: "frontend", Target: "no-source", Rate: 9.0},
	})

	if got := services["redis-cart"].RateSource; got != models.SourceEstimated {
		t.Errorf("borrowed rate source = %q, want %q", got, models.SourceEstimated)
	}
	if got := services["no-source"].Rate; got != 0 {
		t.Errorf("service with an unlabelled edge received rate %v, want 0", got)
	}

	for name, svc := range services {
		if svc.Rate > 0 && svc.RateSource == "" {
			t.Errorf("service %q has rate %v with no source", name, svc.Rate)
		}
		if svc.LatencyP95 > 0 && svc.LatencySource == "" {
			t.Errorf("service %q has p95 latency %v with no source", name, svc.LatencyP95)
		}
	}
}

func TestRequestNamespaceDynamicVsAllowlist(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dynamicHandlers := NewHandlers(nil, nil, nil, nil, nil, "boutique", []string{"boutique"}, true)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/services?namespace=payments", nil)
	ns, ok := dynamicHandlers.requestNamespace(c)
	if !ok || ns != "payments" {
		t.Fatalf("dynamic mode should allow any valid namespace, got ok=%v ns=%q status=%d", ok, ns, rec.Code)
	}

	strictHandlers := NewHandlers(nil, nil, nil, nil, nil, "boutique", []string{"boutique"}, false)
	recStrict := httptest.NewRecorder()
	cStrict, _ := gin.CreateTestContext(recStrict)
	cStrict.Request = httptest.NewRequest(http.MethodGet, "/api/v1/services?namespace=payments", nil)
	_, okStrict := strictHandlers.requestNamespace(cStrict)
	if okStrict || recStrict.Code != http.StatusBadRequest {
		t.Fatalf("strict allowlist should reject unlisted namespace with 400, got ok=%v status=%d", okStrict, recStrict.Code)
	}
}

func TestValidServiceNameAllowsDotsAndUnderscores(t *testing.T) {
	for _, valid := range []string{"frontend", "redis-cart", "my_worker", "api.v1", "Svc_1"} {
		if !validServiceName(valid) {
			t.Errorf("validServiceName(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"", "../secret", "svc/sub", ".leading", "trailing."} {
		if validServiceName(invalid) {
			t.Errorf("validServiceName(%q) = true, want false", invalid)
		}
	}
}

func TestTTLResponseCacheBoundedAndExpires(t *testing.T) {
	responseCache := newResponseCache()
	responseCache.Set("expired", []byte("old"), -time.Second)
	if _, ok := responseCache.Get("expired"); ok {
		t.Fatal("expected expired entry to be evicted on get")
	}

	for i := range maxResponseCacheEntries + 10 {
		responseCache.Set(fmt.Sprintf("k-%d", i), []byte("v"), time.Minute)
	}
	if responseCache.Len() > maxResponseCacheEntries {
		t.Fatalf("cache size = %d, want <= %d", responseCache.Len(), maxResponseCacheEntries)
	}
}

func TestIncidentsEndpointsLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store, err := storage.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	// Build a standalone router backed by our temp store for deterministic lifecycle testing.
	h := NewHandlers(store, nil, nil, nil, nil, "boutique", []string{"boutique"}, true)
	r := gin.New()
	r.GET("/api/v1/incidents", h.GetIncidents)
	r.POST("/api/v1/incidents/:id/acknowledge", h.AcknowledgeIncident)
	r.POST("/api/v1/incidents/:id/resolve", h.ResolveIncident)

	// Empty store must return [] (not null)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/incidents?namespace=boutique", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "[]" {
		t.Fatalf("empty GetIncidents = (%d, %q), want (200, [])", rec.Code, rec.Body.String())
	}

	// Seed an incident and acknowledge + resolve it via HTTP handlers
	seed := models.Incident{
		ID:          "boutique:adservice:error_rate",
		Namespace:   "boutique",
		Service:     "adservice",
		Rule:        "error_rate",
		Category:    "red",
		Detector:    "statistical",
		Severity:    "warning",
		Status:      "active",
		Title:       "adservice error rate 3.0%",
		Occurrences: 1,
		FirstSeenAt: time.Now().UTC().Format(time.RFC3339),
		LastSeenAt:  time.Now().UTC().Format(time.RFC3339),
	}
	if err := store.SetWithTTL("incident:stat:boutique:adservice:error_rate", seed, storage.DefaultRetentionTTL); err != nil {
		t.Fatal(err)
	}

	recAck := httptest.NewRecorder()
	r.ServeHTTP(recAck, httptest.NewRequest(http.MethodPost, "/api/v1/incidents/boutique:adservice:error_rate/acknowledge", nil))
	if recAck.Code != http.StatusOK {
		t.Fatalf("acknowledge status = %d, body=%s", recAck.Code, recAck.Body.String())
	}
	var acked models.Incident
	if err := json.Unmarshal(recAck.Body.Bytes(), &acked); err != nil || acked.Status != "acknowledged" {
		t.Fatalf("expected acknowledged incident, got %+v err=%v", acked, err)
	}

	recRes := httptest.NewRecorder()
	r.ServeHTTP(recRes, httptest.NewRequest(http.MethodPost, "/api/v1/incidents/boutique:adservice:error_rate/resolve", nil))
	if recRes.Code != http.StatusOK {
		t.Fatalf("resolve status = %d, body=%s", recRes.Code, recRes.Body.String())
	}
	var resolved models.Incident
	if err := json.Unmarshal(recRes.Body.Bytes(), &resolved); err != nil || resolved.Status != "resolved" {
		t.Fatalf("expected resolved incident, got %+v err=%v", resolved, err)
	}

	recMissing := httptest.NewRecorder()
	r.ServeHTTP(recMissing, httptest.NewRequest(http.MethodPost, "/api/v1/incidents/boutique:missing:error_rate/acknowledge", nil))
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("missing incident status = %d, want 404", recMissing.Code)
	}
}

type stubInventory struct {
	inv          k8s.NamespaceInventory
	clusterErr   error
	clusterCalls int
}

func (s *stubInventory) GetClusterInfo(context.Context) (*models.ClusterInfo, error) {
	s.clusterCalls++
	if s.clusterErr != nil {
		return nil, s.clusterErr
	}
	return &models.ClusterInfo{Name: "test-cluster", Version: "v1.30.0", Status: "Ready"}, nil
}
func (s *stubInventory) GetNamespaces(context.Context) ([]string, error) {
	return []string{"boutique"}, nil
}
func (s *stubInventory) GetPods(context.Context, string) ([]models.PodInfo, error) {
	return s.inv.Pods, nil
}
func (s *stubInventory) GetPersistentVolumeClaims(context.Context, string) ([]models.PVCInfo, error) {
	return nil, nil
}
func (s *stubInventory) GetServicePortProtocols(context.Context, string) (map[string]string, error) {
	return s.inv.ServiceProtocols, nil
}
func (s *stubInventory) GetDeclaredServiceEndpoints(context.Context, string, string) ([]models.Endpoint, error) {
	return nil, nil
}
func (s *stubInventory) GetNamespaceInventory(context.Context, string) (k8s.NamespaceInventory, error) {
	return s.inv, nil
}
func (s *stubInventory) GetDeploymentRollouts(context.Context, string, string) ([]models.DeploymentRollout, error) {
	return nil, nil
}

func TestGetServicesUsesPodReadyAndExcludesSucceededJobs(t *testing.T) {
	gin.SetMode(gin.TestMode)

	inv := &stubInventory{
		inv: k8s.NamespaceInventory{
			Pods: []models.PodInfo{
				{Name: "cart-abc-1", Namespace: "boutique", WorkloadName: "cart", Status: "Running", Ready: false},
				{Name: "cart-abc-2", Namespace: "boutique", WorkloadName: "cart", Status: "Running", Ready: true},
				{Name: "cart-migrate-job", Namespace: "boutique", WorkloadName: "cart", Status: "Succeeded", Ready: false},
				{Name: "checkout-abc-1", Namespace: "boutique", WorkloadName: "checkout", Status: "Running", Ready: true},
			},
		},
	}

	h := NewHandlers(nil, inv, nil, nil, nil, "boutique", []string{"boutique"}, false)
	r := gin.New()
	r.GET("/api/v1/services", h.GetServices)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/services?namespace=boutique&window=5m", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GetServices status = %d, body=%s", rec.Code, rec.Body.String())
	}

	var svcs []models.Service
	if err := json.Unmarshal(rec.Body.Bytes(), &svcs); err != nil {
		t.Fatalf("unmarshal services: %v", err)
	}
	byName := make(map[string]models.Service, len(svcs))
	for _, s := range svcs {
		byName[s.Name] = s
	}
	cart := byName["cart"]
	if cart.Replicas != 2 || cart.Ready != 1 || cart.Status != "Degraded" {
		t.Fatalf("cart = %+v, want replicas=2 ready=1 status=Degraded", cart)
	}
	checkout := byName["checkout"]
	if checkout.Replicas != 1 || checkout.Ready != 1 || checkout.Status != "Running" {
		t.Fatalf("checkout = %+v, want replicas=1 ready=1 status=Running", checkout)
	}

	podBytes, err := json.Marshal(models.PodInfo{Name: "p1", Status: "Running", Ready: false})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(podBytes), `"ready":false`) {
		t.Fatalf("expected ready:false in PodInfo JSON, got %s", string(podBytes))
	}
}

func TestHandlersValidationNilGuardsAndHealthProbe(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := storage.NewMemoryStore()
	defer store.Close()

	// Seed incidents in two namespaces; strict allowlist only allows "boutique".
	_ = store.SaveIncident(models.Incident{ID: "boutique:api:error_rate", Namespace: "boutique", Service: "api", Rule: "error_rate", Status: "active", Severity: "warning"})
	_ = store.SaveIncident(models.Incident{ID: "secret-ns:db:error_rate", Namespace: "secret-ns", Service: "db", Rule: "error_rate", Status: "active", Severity: "critical"})

	inv := &stubInventory{clusterErr: fmt.Errorf("k8s unreachable")}
	h := NewHandlers(store, inv, nil, nil, nil, "boutique", []string{"boutique"}, false)
	r := gin.New()
	r.GET("/api/v1/logs", h.GetLogs)
	r.GET("/api/v1/logs/volume", h.GetLogVolume)
	r.GET("/api/v1/traces", h.SearchTraces)
	r.PUT("/api/v1/config", h.UpdateConfig)
	r.GET("/api/v1/incidents", h.GetIncidents)
	r.POST("/api/v1/incidents/:id/acknowledge", h.AcknowledgeIncident)
	r.GET("/api/v1/health", h.GetHealth)

	// GetLogs with nil lokiClient must return 200 [] instead of panicking.
	recLogs := httptest.NewRecorder()
	r.ServeHTTP(recLogs, httptest.NewRequest(http.MethodGet, "/api/v1/logs?namespace=boutique", nil))
	if recLogs.Code != http.StatusOK || recLogs.Body.String() != "[]" {
		t.Fatalf("GetLogs nil client = (%d, %q), want (200, [])", recLogs.Code, recLogs.Body.String())
	}

	// GetLogVolume with non-nil lokiClient? Even with nil client it returns early, so test validation with a dummy prom/loki or check SearchTraces?
	// Test SearchTraces minDuration validation (handler rejects before touching tempoClient).
	recTrace := httptest.NewRecorder()
	r.ServeHTTP(recTrace, httptest.NewRequest(http.MethodGet, "/api/v1/traces?namespace=boutique&minDuration=10ms%20||%20true", nil))
	if recTrace.Code != http.StatusBadRequest {
		t.Fatalf("SearchTraces invalid minDuration = %d, want 400", recTrace.Code)
	}

	// UpdateConfig rejects invalid theme, negative refresh, and inverted thresholds; allows refreshInterval=0.
	badCfg := `{"theme":"neon","refreshInterval":15,"timeWindow":"5m","namespace":"boutique","thresholds":{"errorRateWarning":0.01,"errorRateCritical":0.05,"latencyWarning":0.5,"latencyCritical":1.0,"cpuWarning":0.7,"cpuCritical":0.9,"memoryWarning":0.7,"memoryCritical":0.9}}`
	recBadTheme := httptest.NewRecorder()
	r.ServeHTTP(recBadTheme, httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(badCfg)))
	if recBadTheme.Code != http.StatusBadRequest {
		t.Fatalf("invalid theme status = %d, want 400", recBadTheme.Code)
	}

	goodZeroRefresh := `{"theme":"dark","refreshInterval":0,"timeWindow":"5m","namespace":"boutique","thresholds":{"errorRateWarning":0.01,"errorRateCritical":0.05,"latencyWarning":0.5,"latencyCritical":1.0,"cpuWarning":0.7,"cpuCritical":0.9,"memoryWarning":0.7,"memoryCritical":0.9}}`
	recZero := httptest.NewRecorder()
	r.ServeHTTP(recZero, httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(goodZeroRefresh)))
	if recZero.Code != http.StatusOK {
		t.Fatalf("valid zero refresh config status = %d, body=%s", recZero.Code, recZero.Body.String())
	}

	// GetIncidents?namespace=all respects observedNamespaces allowlist.
	recInc := httptest.NewRecorder()
	r.ServeHTTP(recInc, httptest.NewRequest(http.MethodGet, "/api/v1/incidents?namespace=all", nil))
	if recInc.Code != http.StatusOK {
		t.Fatalf("GetIncidents status = %d", recInc.Code)
	}
	if strings.Contains(recInc.Body.String(), "secret-ns") {
		t.Fatalf("GetIncidents?namespace=all leaked disallowed namespace: %s", recInc.Body.String())
	}

	// Invalid rule segment in incident ID is rejected.
	recBadRule := httptest.NewRecorder()
	r.ServeHTTP(recBadRule, httptest.NewRequest(http.MethodPost, "/api/v1/incidents/boutique:api:bad$rule/acknowledge", nil))
	if recBadRule.Code != http.StatusBadRequest {
		t.Fatalf("invalid rule segment status = %d, want 400", recBadRule.Code)
	}

	// Health returns 200 by default and 503 on ?probe=readiness when degraded.
	recLive := httptest.NewRecorder()
	r.ServeHTTP(recLive, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if recLive.Code != http.StatusOK || !strings.Contains(recLive.Body.String(), `"status":"degraded"`) {
		t.Fatalf("GetHealth live = (%d, %s)", recLive.Code, recLive.Body.String())
	}
	if strings.Contains(recLive.Body.String(), "k8s unreachable") {
		t.Fatalf("GetHealth leaked raw dependency error: %s", recLive.Body.String())
	}
	recReady := httptest.NewRecorder()
	r.ServeHTTP(recReady, httptest.NewRequest(http.MethodGet, "/api/v1/health?probe=readiness", nil))
	if recReady.Code != http.StatusServiceUnavailable {
		t.Fatalf("GetHealth readiness = %d, want 503", recReady.Code)
	}
	if inv.clusterCalls != 1 {
		t.Fatalf("expected cached health probe to call GetClusterInfo once, got %d", inv.clusterCalls)
	}

	// GetLogs rejects invalid extraPods entries.
	recBadExtra := httptest.NewRecorder()
	r.ServeHTTP(recBadExtra, httptest.NewRequest(http.MethodGet, "/api/v1/logs?namespace=boutique&pod=adservice&extraPods=BAD_POD!", nil))
	if recBadExtra.Code != http.StatusBadRequest {
		t.Fatalf("GetLogs invalid extraPods = %d, want 400", recBadExtra.Code)
	}

	// Custom time range & ServiceMetrics / SearchTraces parameter validation.
	r.GET("/api/v1/services", h.GetServices)
	r.GET("/api/v1/services/:name/metrics", h.GetServiceMetrics)

	recBadRange := httptest.NewRecorder()
	r.ServeHTTP(recBadRange, httptest.NewRequest(http.MethodGet, "/api/v1/services?namespace=boutique&start=1700000000", nil))
	if recBadRange.Code != http.StatusBadRequest {
		t.Fatalf("lone start param status = %d, want 400", recBadRange.Code)
	}

	recTooLong := httptest.NewRecorder()
	r.ServeHTTP(recTooLong, httptest.NewRequest(http.MethodGet, "/api/v1/services?namespace=boutique&start=1700000000&end=1703000000", nil))
	if recTooLong.Code != http.StatusBadRequest {
		t.Fatalf(">30d range status = %d, want 400", recTooLong.Code)
	}

	recValidCustom := httptest.NewRecorder()
	r.ServeHTTP(recValidCustom, httptest.NewRequest(http.MethodGet, "/api/v1/services?namespace=boutique&start=1700000000&end=1700003600", nil))
	if recValidCustom.Code != http.StatusOK {
		t.Fatalf("valid custom range GetServices = %d, body=%s", recValidCustom.Code, recValidCustom.Body.String())
	}

	recMetrics := httptest.NewRecorder()
	r.ServeHTTP(recMetrics, httptest.NewRequest(http.MethodGet, "/api/v1/services/checkout/metrics?namespace=boutique&window=1h", nil))
	if recMetrics.Code != http.StatusOK || !strings.Contains(recMetrics.Body.String(), `"markersAvailable":true`) {
		t.Fatalf("GetServiceMetrics = (%d, %s)", recMetrics.Code, recMetrics.Body.String())
	}

	hNilK8s := NewHandlers(store, nil, nil, nil, nil, "boutique", []string{"boutique"}, false)
	rNilK8s := gin.New()
	rNilK8s.GET("/api/v1/services/:name/metrics", hNilK8s.GetServiceMetrics)
	recMetricsNil := httptest.NewRecorder()
	rNilK8s.ServeHTTP(recMetricsNil, httptest.NewRequest(http.MethodGet, "/api/v1/services/checkout/metrics?namespace=boutique&window=1h", nil))
	if recMetricsNil.Code != http.StatusOK || !strings.Contains(recMetricsNil.Body.String(), `"markersAvailable":false`) {
		t.Fatalf("GetServiceMetrics nil k8s = (%d, %s)", recMetricsNil.Code, recMetricsNil.Body.String())
	}

	recBadSort := httptest.NewRecorder()
	r.ServeHTTP(recBadSort, httptest.NewRequest(http.MethodGet, "/api/v1/traces?namespace=boutique&sort=bogus", nil))
	if recBadSort.Code != http.StatusBadRequest {
		t.Fatalf("invalid sort status = %d, want 400", recBadSort.Code)
	}

	recBadTarget := httptest.NewRecorder()
	r.ServeHTTP(recBadTarget, httptest.NewRequest(http.MethodGet, "/api/v1/traces?namespace=boutique&targetService=bad!svc", nil))
	if recBadTarget.Code != http.StatusBadRequest {
		t.Fatalf("invalid targetService status = %d, want 400", recBadTarget.Code)
	}

	// Ensure prometheus import stays used if needed in future or check Endpoints nil-safe.
	_ = prometheus.WorkloadREDSnapshot{}
}

type failingMetricsReader struct {
	prometheus.MetricsReader
	err error
}

func (f failingMetricsReader) FetchServiceTimeSeries(context.Context, string, string, int64, int64, int64) (prometheus.ServiceTimeSeriesData, error) {
	return prometheus.ServiceTimeSeriesData{}, f.err
}

func TestInternalErrorsDoNotLeakUpstreamDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Direct helper check.
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/traces/abc", nil)
	respondInternalError(c, "load trace", fmt.Errorf(`tempo trace failed: Get "http://tempo.monitoring.svc:3200/api/traces/abc": dial tcp 10.0.0.1:3200: connection refused`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if body := rec.Body.String(); strings.Contains(body, "tempo.monitoring") || strings.Contains(body, "10.0.0.1") {
		t.Fatalf("internal error leaked upstream details: %s", body)
	}
	if !strings.Contains(rec.Body.String(), `"error":"internal server error"`) {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}

	// Service metrics must report a stable error instead of upstream URL text.
	h := NewHandlers(nil, nil, failingMetricsReader{err: fmt.Errorf(`prometheus query failed: Get "http://prometheus.monitoring.svc:9090/api/v1/query_range": context deadline exceeded`)}, nil, nil, "boutique", []string{"boutique"}, false)
	r := gin.New()
	r.GET("/api/v1/services/:name/metrics", h.GetServiceMetrics)
	recMetrics := httptest.NewRecorder()
	r.ServeHTTP(recMetrics, httptest.NewRequest(http.MethodGet, "/api/v1/services/checkout/metrics?namespace=boutique&window=1h", nil))
	if recMetrics.Code != http.StatusOK {
		t.Fatalf("metrics status = %d, want 200", recMetrics.Code)
	}
	body := recMetrics.Body.String()
	if strings.Contains(body, "prometheus.monitoring") || strings.Contains(body, "deadline exceeded") {
		t.Fatalf("metrics response leaked upstream details: %s", body)
	}
	if !strings.Contains(body, `"metricsError":"upstream metrics query failed"`) {
		t.Fatalf("metrics response missing sanitized error: %s", body)
	}
}

func TestPodBelongsToWorkload(t *testing.T) {
	cases := []struct {
		pod    string
		target string
		want   bool
	}{
		{"api", "api", true},
		{"api-0", "api", true},
		{"api-6d8f9c7b5-abcde", "api", true},
		{"api-fghjk", "api", true},
		{"api-gateway-6d8f9c7b5-abcde", "api", false},
		{"adservice-v2-6d8f9c7b5-abcde", "adservice", false},
	}
	for _, tc := range cases {
		if got := podBelongsToWorkload(tc.pod, tc.target); got != tc.want {
			t.Errorf("podBelongsToWorkload(%q, %q) = %v, want %v", tc.pod, tc.target, got, tc.want)
		}
	}
}
