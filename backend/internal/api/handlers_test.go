package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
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
