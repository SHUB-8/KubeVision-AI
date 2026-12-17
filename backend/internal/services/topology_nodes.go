package services

import (
	"os"
	"strings"

	"github.com/kubevision/backend/models"
)

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func namespaceFromAddress(address string) string {
	host := address
	if colon := strings.Index(host, ":"); colon >= 0 {
		host = host[:colon]
	}
	parts := strings.Split(host, ".")
	if len(parts) >= 4 && parts[2] == "svc" {
		return parts[1]
	}
	return ""
}

func ensureTopologyNode(nodeMap map[string]models.Node, name, endpointNamespace, selectedNamespace string, serviceProtocols map[string]string) string {
	if endpointNamespace == "" {
		endpointNamespace = namespaceFromAddress(name)
	}
	if endpointNamespace != "" && endpointNamespace != selectedNamespace {
		id := endpointNamespace + "/" + name
		if _, exists := nodeMap[id]; !exists {
			nodeMap[id] = models.Node{ID: id, Label: name, Type: "cross-namespace", Namespace: endpointNamespace}
		}
		return id
	}
	if protocol, exists := serviceProtocols[name]; exists {
		nodeMap[name] = models.Node{ID: name, Label: name, Type: "service", Namespace: selectedNamespace, Protocol: protocol}
		return name
	}
	id := "external:" + name
	if _, exists := nodeMap[id]; !exists {
		nodeMap[id] = models.Node{ID: id, Label: name, Type: "external", Namespace: endpointNamespace}
	}
	return id
}

func resolveTarget(addr string, ipToService map[string]string) string {
	clean := extractServiceFromAddress(addr)
	if svc, ok := ipToService[clean]; ok {
		return svc
	}
	// Strip standard Kubernetes DNS domain suffixes: "svc.namespace.svc.cluster.local" -> "svc"
	if idx := strings.Index(clean, "."); idx > 0 {
		clean = clean[:idx]
	}
	return clean
}

func extractServiceFromAddress(addr string) string {
	if idx := strings.Index(addr, ":"); idx > 0 {
		return addr[:idx]
	}
	return addr
}

var (
	defaultSystemWorkloads = []string{
		"coredns", "kube-dns", "obi", "tempo", "prometheus", "loki", "fluent-bit", "opentelemetry-operator",
	}
	defaultDatabasePatterns = []string{
		"redis", "postgres", "mysql", "mongo", "mariadb", "cassandra", "memcached", "database", "cache",
	}
	defaultTrafficGeneratorPatterns = []string{
		"loadgenerator", "locust", "jmeter", "k6",
	}
)

func envPatterns(envKey string, defaults []string) []string {
	raw := strings.TrimSpace(os.Getenv(envKey))
	if raw == "" {
		return defaults
	}
	out := make([]string, 0, 8)
	for item := range strings.SplitSeq(raw, ",") {
		if trimmed := strings.ToLower(strings.TrimSpace(item)); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return defaults
	}
	return out
}

func isSystemWorkload(name string) bool {
	lower := strings.ToLower(name)
	for _, pat := range envPatterns("SYSTEM_WORKLOADS", defaultSystemWorkloads) {
		if lower == pat {
			return true
		}
	}
	return false
}

func isDatabaseOrCache(name string) bool {
	lower := strings.ToLower(name)
	for _, pat := range envPatterns("DATABASE_PATTERNS", defaultDatabasePatterns) {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

func isTrafficGenerator(name string) bool {
	lower := strings.ToLower(name)
	for _, pat := range envPatterns("TRAFFIC_GENERATOR_PATTERNS", defaultTrafficGeneratorPatterns) {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}
