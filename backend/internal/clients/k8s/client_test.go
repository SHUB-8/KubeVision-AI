package k8s

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestExtractServiceName(t *testing.T) {
	tests := []struct {
		podName  string
		expected string
	}{
		{"frontend-6b474476c4-abcde", "frontend"},
		{"cartservice-7d88b48b94-xyz12", "cartservice"},
		{"redis-cart-0", "redis-cart"},
		{"standalone", "standalone"},
	}

	for _, tc := range tests {
		got := ExtractServiceName(tc.podName)
		if got != tc.expected {
			t.Errorf("ExtractServiceName(%q) = %q, want %q", tc.podName, got, tc.expected)
		}
	}
}

func TestExtractWorkloadName(t *testing.T) {
	if got := ExtractWorkloadName(nil); got != "" {
		t.Errorf("ExtractWorkloadName(nil) = %q, want empty", got)
	}

	podWithLabel := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "pod-12345-abcde",
			Labels: map[string]string{
				"app.kubernetes.io/name": "paymentservice",
			},
		},
	}
	if got := ExtractWorkloadName(podWithLabel); got != "paymentservice" {
		t.Errorf("ExtractWorkloadName() = %q, want paymentservice", got)
	}

	podWithOwnerRS := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "emailservice-6b474476c4-xyz12",
			OwnerReferences: []metav1.OwnerReference{
				{
					Kind: "ReplicaSet",
					Name: "emailservice-6b474476c4",
				},
			},
		},
	}
	if got := ExtractWorkloadName(podWithOwnerRS); got != "emailservice" {
		t.Errorf("ExtractWorkloadName() = %q, want emailservice", got)
	}
}

func TestDetectProtocolFromPort(t *testing.T) {
	httpProto := "http"
	if got := DetectProtocolFromPort("web", &httpProto, 80); got != "HTTP/1.1" {
		t.Errorf("expected HTTP/1.1, got %q", got)
	}
	grpcProto := "grpc"
	if got := DetectProtocolFromPort("rpc", &grpcProto, 50051); got != "gRPC" {
		t.Errorf("expected gRPC, got %q", got)
	}
	if got := DetectProtocolFromPort("redis", nil, 6379); got != "Redis (RESP)" {
		t.Errorf("expected Redis (RESP), got %q", got)
	}
}

func TestFilterUserNamespaces(t *testing.T) {
	input := []string{"kube-system", "monitoring", "default", "boutique", "my-app", "kube-public", "kube-node-lease", "boutique"}
	got := FilterUserNamespaces(input)
	want := []string{"default", "boutique", "my-app"}
	if len(got) != len(want) {
		t.Fatalf("FilterUserNamespaces = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d] = %q, want %q", i, got[i], want[i])
		}
	}

	kept := FilterUserNamespaces([]string{"monitoring", "boutique"}, "monitoring")
	if len(kept) != 2 || kept[0] != "monitoring" {
		t.Errorf("expected keep list to retain monitoring, got %v", kept)
	}
}

func TestGetNamespaceInventorySingleCachedFetch(t *testing.T) {
	cs := fake.NewClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "frontend-abc-123",
				Namespace: "boutique",
				Labels:    map[string]string{"app": "frontend"},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.42.0.10"},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "frontend", Namespace: "boutique"},
			Spec: corev1.ServiceSpec{
				ClusterIP: "10.43.0.10",
				Ports:     []corev1.ServicePort{{Name: "http", Port: 8080}},
			},
		},
	)

	var podLists, svcLists int
	cs.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		podLists++
		return false, nil, nil
	})
	cs.PrependReactor("list", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
		svcLists++
		return false, nil, nil
	})

	client := NewClientWithClientset(cs, "k3s")
	inv, err := client.GetNamespaceInventory(context.Background(), "boutique")
	if err != nil {
		t.Fatalf("GetNamespaceInventory: %v", err)
	}
	if len(inv.Pods) != 1 || inv.IPToService["10.42.0.10"] != "frontend" || inv.IPToService["10.43.0.10"] != "frontend" {
		t.Fatalf("unexpected inventory: %+v", inv)
	}
	if inv.ServiceProtocols["frontend"] != "HTTP/1.1" {
		t.Fatalf("expected HTTP/1.1 protocol, got %q", inv.ServiceProtocols["frontend"])
	}

	// Subsequent calls within TTL hit cache without extra API server List calls.
	if _, err := client.GetServicePortProtocols(context.Background(), "boutique"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetPodIPs(context.Background(), "boutique"); err != nil {
		t.Fatal(err)
	}
	if podLists != 1 || svcLists != 1 {
		t.Fatalf("expected 1 pod list and 1 service list, got pods=%d svcs=%d", podLists, svcLists)
	}
}
