package k8s

import (
	"context"
	"testing"
	"time"

	"github.com/kubevision/backend/models"
	appsv1 "k8s.io/api/apps/v1"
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
	if got := DetectProtocolFromPort("", nil, 9555); got != "TCP" {
		t.Errorf("expected TCP by default for unannotated port 9555, got %q", got)
	}
	t.Setenv("EXTRA_GRPC_PORTS", "9555, 7070")
	if got := DetectProtocolFromPort("", nil, 9555); got != "gRPC" {
		t.Errorf("expected gRPC with EXTRA_GRPC_PORTS=9555, got %q", got)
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

	t.Setenv("SYSTEM_NAMESPACES", "kube-system,infra")
	if !IsSystemNamespace("infra") || IsSystemNamespace("monitoring") {
		t.Errorf("expected SYSTEM_NAMESPACES override to apply cleanly")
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
	if _, err := client.GetPods(context.Background(), "boutique"); err != nil {
		t.Fatal(err)
	}
	if podLists != 1 || svcLists != 1 {
		t.Fatalf("expected 1 pod list and 1 service list, got pods=%d svcs=%d", podLists, svcLists)
	}
}

func TestGetDeploymentRolloutsAndPodImages(t *testing.T) {
	t1 := metav1.NewTime(time.Unix(1_700_000_000, 0))
	t2 := metav1.NewTime(time.Unix(1_700_000_600, 0))
	cs := fake.NewClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "checkoutservice", Namespace: "boutique"},
		},
		&appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "checkoutservice-v1",
				Namespace:         "boutique",
				Annotations:       map[string]string{"deployment.kubernetes.io/revision": "1"},
				CreationTimestamp: t1,
				OwnerReferences:   []metav1.OwnerReference{{Kind: "Deployment", Name: "checkoutservice"}},
			},
			Spec: appsv1.ReplicaSetSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "server", Image: "repo/checkout:v1.0.0"}}},
				},
			},
		},
		&appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "checkoutservice-v2",
				Namespace:         "boutique",
				Annotations:       map[string]string{"deployment.kubernetes.io/revision": "2"},
				CreationTimestamp: t2,
				OwnerReferences:   []metav1.OwnerReference{{Kind: "Deployment", Name: "checkoutservice"}},
			},
			Spec: appsv1.ReplicaSetSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "server", Image: "repo/checkout:v1.0.1"}}},
				},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "checkoutservice-v2-abc", Namespace: "boutique"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "server", Image: "repo/checkout:v1.0.1"}}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		},
	)

	client := NewClientWithClientset(cs, "k3s")
	rollouts, err := client.GetDeploymentRollouts(context.Background(), "boutique", "checkoutservice")
	if err != nil {
		t.Fatalf("GetDeploymentRollouts: %v", err)
	}
	if len(rollouts) != 2 || rollouts[0].Revision != "2" || rollouts[0].Summary != "checkout:v1.0.0 -> checkout:v1.0.1" {
		t.Fatalf("unexpected rollouts: %+v", rollouts)
	}

	pods, err := client.GetPods(context.Background(), "boutique")
	if err != nil {
		t.Fatalf("GetPods: %v", err)
	}
	if len(pods) != 1 || len(pods[0].Images) != 1 || pods[0].Images[0] != "repo/checkout:v1.0.1" {
		t.Fatalf("expected pod image metadata, got %+v", pods)
	}
}

func TestGetPodsHealthExtraction(t *testing.T) {
	now := metav1.Now()
	cs := fake.NewClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "init-fail", Namespace: "app"},
			Status: corev1.PodStatus{
				Phase: corev1.PodPending,
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name:         "init-db",
					RestartCount: 4,
					State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "not-ready-cond", Namespace: "app"},
			Status: corev1.PodStatus{
				Phase:             corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true}},
				Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "terminating-pod", Namespace: "app", DeletionTimestamp: &now, Finalizers: []string{"test"}},
			Status: corev1.PodStatus{
				Phase:             corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "multi-ctr", Namespace: "app"},
			Status: corev1.PodStatus{
				Phase: corev1.PodPending,
				ContainerStatuses: []corev1.ContainerStatus{
					{Name: "sidecar", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}},
					{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}},
				},
			},
		},
	)

	client := NewClientWithClientset(cs, "k3s")
	pods, err := client.GetPods(context.Background(), "app")
	if err != nil {
		t.Fatalf("GetPods: %v", err)
	}
	byName := map[string]models.PodInfo{}
	for _, p := range pods {
		byName[p.Name] = p
	}
	if p := byName["init-fail"]; p.Ready || p.Restart != 4 || p.WaitingReason != "CrashLoopBackOff" {
		t.Fatalf("unexpected init-fail: %+v", p)
	}
	if p := byName["not-ready-cond"]; p.Ready {
		t.Fatalf("expected PodReady=False pod to be unready: %+v", p)
	}
	if p := byName["terminating-pod"]; p.Status != "Terminating" || p.Ready {
		t.Fatalf("expected terminating pod status/unready: %+v", p)
	}
	if p := byName["multi-ctr"]; p.WaitingReason != "CrashLoopBackOff" {
		t.Fatalf("expected higher-severity WaitingReason CrashLoopBackOff, got %+v", p)
	}
}
