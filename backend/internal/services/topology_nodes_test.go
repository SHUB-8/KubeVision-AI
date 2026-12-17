package services

import "testing"

func TestTopologyNodePatternEnvOverrides(t *testing.T) {
	if !isSystemWorkload("coredns") || !isDatabaseOrCache("redis-cart") || !isTrafficGenerator("loadgenerator") {
		t.Fatal("expected default workload/database/traffic-generator patterns to match")
	}

	t.Setenv("SYSTEM_WORKLOADS", "custom-ingress")
	if isSystemWorkload("coredns") || !isSystemWorkload("custom-ingress") {
		t.Fatal("expected SYSTEM_WORKLOADS env override to apply")
	}

	t.Setenv("DATABASE_PATTERNS", "valkey")
	if isDatabaseOrCache("redis-cart") || !isDatabaseOrCache("valkey-primary") {
		t.Fatal("expected DATABASE_PATTERNS env override to apply")
	}

	t.Setenv("TRAFFIC_GENERATOR_PATTERNS", "vegeta")
	if isTrafficGenerator("loadgenerator") || !isTrafficGenerator("vegeta-runner") {
		t.Fatal("expected TRAFFIC_GENERATOR_PATTERNS env override to apply")
	}
}
