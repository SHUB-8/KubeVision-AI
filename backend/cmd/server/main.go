package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/kubevision/backend/internal/api"
	"github.com/kubevision/backend/internal/clients/k8s"
	"github.com/kubevision/backend/internal/clients/loki"
	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/internal/clients/tempo"
	"github.com/kubevision/backend/internal/storage"
	"github.com/kubevision/backend/models"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

func resolveTelemetryEndpoints(mode string, lookup func(string) string) (promURL, lokiURL, tempoURL string, err error) {
	promURL = strings.TrimSpace(lookup("PROMETHEUS_URL"))
	lokiURL = strings.TrimSpace(lookup("LOKI_URL"))
	tempoURL = strings.TrimSpace(lookup("TEMPO_URL"))

	if mode == "production" {
		if promURL == "" || lokiURL == "" || tempoURL == "" {
			return "", "", "", fmt.Errorf("PROMETHEUS_URL, LOKI_URL, and TEMPO_URL must be set when KUBEVISION_MODE=production")
		}
		return promURL, lokiURL, tempoURL, nil
	}

	if promURL == "" {
		promURL = "http://localhost:9090"
	}
	if lokiURL == "" {
		lokiURL = "http://localhost:3100"
	}
	if tempoURL == "" {
		tempoURL = "http://localhost:3200"
	}
	return promURL, lokiURL, tempoURL, nil
}

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8090"
	}

	mode := strings.ToLower(strings.TrimSpace(os.Getenv("KUBEVISION_MODE")))
	if mode == "" {
		if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
			mode = "production"
		} else {
			mode = "development"
		}
	}
	if mode != "development" && mode != "production" {
		log.Fatalf("KUBEVISION_MODE must be development or production")
	}

	promURL, lokiURL, tempoURL, err := resolveTelemetryEndpoints(mode, os.Getenv)
	if err != nil {
		log.Fatal(err)
	}

	dbPath := os.Getenv("DB_PATH")
	if dbPath == "" {
		dbPath = "./data/kubevision"
	}

	defaultNamespace := strings.TrimSpace(os.Getenv("OBSERVED_NAMESPACE"))
	if defaultNamespace == "" {
		defaultNamespace = models.DefaultNamespace
	}
	if len(validation.IsDNS1123Label(defaultNamespace)) != 0 {
		log.Fatalf("Invalid OBSERVED_NAMESPACE %q: must be a valid Kubernetes namespace", defaultNamespace)
	}
	rawObserved := strings.TrimSpace(os.Getenv("OBSERVED_NAMESPACES"))
	dynamicNamespaces := rawObserved == "" || rawObserved == "*"
	var observedNamespaces []string
	if dynamicNamespaces {
		observedNamespaces = []string{defaultNamespace}
	} else {
		var err error
		observedNamespaces, defaultNamespace, err = parseObservedNamespaces(rawObserved, defaultNamespace)
		if err != nil {
			log.Fatalf("Invalid observed namespace configuration: %v", err)
		}
	}

	clusterName := os.Getenv("CLUSTER_NAME")
	if clusterName == "" {
		clusterName = models.DefaultCluster
	}

	log.Println("KubeVision Backend starting...")
	log.Printf("Prometheus: %s", promURL)
	log.Printf("Loki:       %s", lokiURL)
	log.Printf("Tempo:      %s", tempoURL)
	if dynamicNamespaces {
		log.Printf("Namespaces: * (cluster-wide user namespaces; default=%s)", defaultNamespace)
	} else {
		log.Printf("Namespaces: %s", strings.Join(observedNamespaces, ","))
	}
	apiToken := os.Getenv("API_TOKEN")
	if apiToken != strings.TrimSpace(apiToken) {
		log.Fatal("API_TOKEN must not contain leading or trailing whitespace")
	}
	if mode == "production" && len(apiToken) < 32 {
		log.Fatal("API_TOKEN must contain at least 32 characters when KUBEVISION_MODE=production")
	}
	allowedOrigins := splitNonEmpty(os.Getenv("CORS_ALLOWED_ORIGINS"))
	listenHost := strings.TrimSpace(os.Getenv("LISTEN_HOST"))
	if listenHost == "" {
		if mode == "production" {
			listenHost = "0.0.0.0"
		} else {
			listenHost = "127.0.0.1"
		}
	}

	if err := os.MkdirAll(dbPath, 0755); err != nil {
		log.Fatalf("Failed to create data directory: %v", err)
	}

	store, err := storage.NewStore(dbPath)
	if err != nil {
		log.Fatalf("Failed to initialize storage: %v", err)
	}
	defer store.Close()
	log.Println("BadgerDB initialized")
	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	var background sync.WaitGroup
	background.Add(1)
	go func() {
		defer background.Done()
		store.RunValueLogGC(5*time.Minute, 0.5, runCtx.Done())
	}()

	promClient := prometheus.NewClient(promURL)
	lokiClient := loki.NewClient(lokiURL)
	tempoClient := tempo.NewClient(tempoURL)

	var k8sInventory k8s.Inventory
	k8sClient, err := k8s.NewClient(clusterName)
	if err != nil {
		log.Printf("Warning: K8s client failed: %v", err)
		log.Println("Running in limited mode - K8s endpoints will be unavailable")
	} else {
		k8sInventory = k8sClient
		background.Add(1)
		go func() {
			defer background.Done()
			persistWarning := func(event *corev1.Event) {
				record := k8s.EventRecord(event)
				if err := store.UpsertK8sEvent(record); err != nil {
					log.Printf("WARN failed to persist Kubernetes Warning Event %s/%s: %v", record.Namespace, record.Name, err)
				}
			}
			var err error
			if dynamicNamespaces {
				err = k8sClient.WatchAllWarningEvents(runCtx, true, persistWarning)
			} else {
				err = k8sClient.WatchWarningEvents(runCtx, observedNamespaces, persistWarning)
			}
			if err != nil && err != context.Canceled {
				log.Printf("WARN Kubernetes Warning Event informer stopped: %v", err)
			}
		}()
	}

	router := api.SetupRoutes(runCtx, store, k8sInventory, promClient, lokiClient, tempoClient, api.RouteConfig{
		DefaultNamespace:   defaultNamespace,
		ObservedNamespaces: observedNamespaces,
		DynamicNamespaces:  dynamicNamespaces,
		APIToken:           apiToken,
		AllowedOrigins:     allowedOrigins,
	})

	frontendDist := os.Getenv("FRONTEND_DIR")
	if frontendDist == "" {
		frontendDist = "../frontend/dist"
	}
	if _, err := os.Stat(frontendDist); err == nil {
		router.Static("/assets", frontendDist+"/assets")
		router.StaticFile("/", frontendDist+"/index.html")
		router.StaticFile("/favicon.ico", frontendDist+"/favicon.ico")
		router.NoRoute(noRouteHandler(frontendDist))
		log.Printf("Serving frontend from %s", frontendDist)
	}

	srv := &http.Server{
		Addr:              net.JoinHostPort(listenHost, port),
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      45 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	go func() {
		log.Printf("Server listening on %s", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server failed: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("Shutting down server...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		log.Fatalf("Server forced to shutdown: %v", err)
	}
	cancelRun()
	background.Wait()
	fmt.Println("Server exited gracefully")
}

func noRouteHandler(frontendDist string) gin.HandlerFunc {
	return func(c *gin.Context) {
		// SPA fallback for anything that is not an API path. A mistyped API
		// path must read as 404 JSON, not as index.html with a 200.
		if p := c.Request.URL.Path; p == "/api" || strings.HasPrefix(p, "/api/") {
			c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
			return
		}
		c.File(frontendDist + "/index.html")
	}
}

func parseObservedNamespaces(raw, preferred string) ([]string, string, error) {
	entries := splitNonEmpty(raw)
	if len(entries) == 0 {
		entries = []string{preferred}
	}

	namespaces := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, namespace := range entries {
		if len(validation.IsDNS1123Label(namespace)) != 0 {
			return nil, "", fmt.Errorf("%q is not a valid Kubernetes namespace", namespace)
		}
		if _, ok := seen[namespace]; ok {
			continue
		}
		seen[namespace] = struct{}{}
		namespaces = append(namespaces, namespace)
	}
	if len(namespaces) == 0 {
		return nil, "", fmt.Errorf("at least one observed namespace is required")
	}

	if preferred == "" || !contains(namespaces, preferred) {
		if raw != "" && preferred != "" && os.Getenv("OBSERVED_NAMESPACE") != "" {
			return nil, "", fmt.Errorf("OBSERVED_NAMESPACE %q must be included in OBSERVED_NAMESPACES", preferred)
		}
		preferred = namespaces[0]
	}
	return namespaces, preferred, nil
}

func splitNonEmpty(raw string) []string {
	var values []string
	for _, value := range strings.Split(raw, ",") {
		if value = strings.TrimSpace(value); value != "" {
			values = append(values, value)
		}
	}
	return values
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
