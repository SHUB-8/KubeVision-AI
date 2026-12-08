package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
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
	cache := &ttlResponseCache{entries: make(map[string]cachedResponseEntry)}
	cache.set("expired", []byte("old"), -time.Second)
	if _, ok := cache.get("expired"); ok {
		t.Fatal("expected expired entry to be evicted on get")
	}

	for i := 0; i < maxResponseCacheEntries+10; i++ {
		cache.set(fmt.Sprintf("k-%d", i), []byte("v"), time.Minute)
	}
	if len(cache.entries) > maxResponseCacheEntries {
		t.Fatalf("cache size = %d, want <= %d", len(cache.entries), maxResponseCacheEntries)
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
