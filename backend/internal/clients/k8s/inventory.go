package k8s

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/kubevision/backend/models"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Inventory defines the Kubernetes read seam consumed by backend handlers and services.
type Inventory interface {
	GetClusterInfo(ctx context.Context) (*models.ClusterInfo, error)
	GetNamespaces(ctx context.Context) ([]string, error)
	GetPods(ctx context.Context, namespace string) ([]models.PodInfo, error)
	GetPersistentVolumeClaims(ctx context.Context, namespace string) ([]models.PVCInfo, error)
	GetServicePortProtocols(ctx context.Context, namespace string) (map[string]string, error)
	GetDeclaredServiceEndpoints(ctx context.Context, namespace, serviceName string) ([]models.Endpoint, error)
	GetNamespaceInventory(ctx context.Context, namespace string) (NamespaceInventory, error)
}

// NamespaceInventory holds a consolidated snapshot of a namespace's pods,
// service protocols, and IP-to-workload mappings from a single Pods+Services read.
type NamespaceInventory struct {
	Pods              []models.PodInfo
	PodIPs            map[string]string
	ServiceClusterIPs map[string]string
	ServiceProtocols  map[string]string
	IPToService       map[string]string
}

type serviceInventory struct {
	clusterIPs map[string]string
	protocols  map[string]string
}

type cacheEntry[T any] struct {
	val     T
	expires time.Time
}

type flightCall[T any] struct {
	wg  sync.WaitGroup
	val T
	err error
}

type ttlSingleflightCache[T any] struct {
	ttl    time.Duration
	mu     sync.Mutex
	items  map[string]cacheEntry[T]
	flight map[string]*flightCall[T]
}

func newTTLSingleflightCache[T any](ttl time.Duration) *ttlSingleflightCache[T] {
	return &ttlSingleflightCache[T]{
		ttl:    ttl,
		items:  make(map[string]cacheEntry[T]),
		flight: make(map[string]*flightCall[T]),
	}
}

func (c *ttlSingleflightCache[T]) getOrLoad(key string, load func() (T, error)) (T, error) {
	c.mu.Lock()
	if entry, ok := c.items[key]; ok && time.Now().Before(entry.expires) {
		val := entry.val
		c.mu.Unlock()
		return val, nil
	}
	if call, ok := c.flight[key]; ok {
		c.mu.Unlock()
		call.wg.Wait()
		return call.val, call.err
	}
	call := new(flightCall[T])
	call.wg.Add(1)
	if c.flight == nil {
		c.flight = make(map[string]*flightCall[T])
	}
	c.flight[key] = call
	c.mu.Unlock()

	call.val, call.err = load()
	if call.err == nil {
		c.mu.Lock()
		if c.items == nil {
			c.items = make(map[string]cacheEntry[T])
		}
		c.items[key] = cacheEntry[T]{val: call.val, expires: time.Now().Add(c.ttl)}
		c.mu.Unlock()
	}
	call.wg.Done()

	c.mu.Lock()
	delete(c.flight, key)
	c.mu.Unlock()

	return call.val, call.err
}

// PodWorkloadName returns the pod's resolved workload name, falling back to
// pod-name prefix extraction when WorkloadName is unset.
func PodWorkloadName(pod models.PodInfo) string {
	if pod.WorkloadName != "" {
		return pod.WorkloadName
	}
	return ExtractServiceName(pod.Name)
}

func (c *Client) getServiceInventory(ctx context.Context, namespace string) (serviceInventory, error) {
	if c.svcCache == nil {
		c.svcCache = newTTLSingleflightCache[serviceInventory](podsCacheTTL)
	}
	return c.svcCache.getOrLoad(namespace, func() (serviceInventory, error) {
		reqCtx, cancel := c.ctx(ctx)
		defer cancel()

		list, err := c.clientset.CoreV1().Services(namespace).List(reqCtx, metav1.ListOptions{})
		if err != nil {
			return serviceInventory{}, fmt.Errorf("failed to list services: %w", err)
		}

		clusterIPs := make(map[string]string, len(list.Items))
		protocols := make(map[string]string, len(list.Items))
		for _, svc := range list.Items {
			if svc.Spec.ClusterIP != "" && svc.Spec.ClusterIP != "None" {
				clusterIPs[svc.Spec.ClusterIP] = svc.Name
			}
			protocols[svc.Name] = servicePrimaryProtocol(svc.Spec.Ports)
		}
		return serviceInventory{clusterIPs: clusterIPs, protocols: protocols}, nil
	})
}

func servicePrimaryProtocol(ports []corev1.ServicePort) string {
	var proto string
	for _, port := range ports {
		detected := DetectProtocolFromPort(port.Name, port.AppProtocol, port.Port)
		if detected != "" && detected != "TCP" {
			return detected
		}
		if proto == "" {
			proto = detected
		}
	}
	if proto == "" {
		return "TCP"
	}
	return proto
}

func cloneStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return map[string]string{}
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// GetNamespaceInventory loads pods and services for a namespace using a single
// cached Pods list and a single cached Services list.
func (c *Client) GetNamespaceInventory(ctx context.Context, namespace string) (NamespaceInventory, error) {
	pods, err := c.GetPods(ctx, namespace)
	if err != nil {
		return NamespaceInventory{}, err
	}

	podIPs := make(map[string]string, len(pods))
	for _, pod := range pods {
		if pod.IP != "" {
			podIPs[pod.IP] = PodWorkloadName(pod)
		}
	}

	var clusterIPs, protocols map[string]string
	if svcInv, svcErr := c.getServiceInventory(ctx, namespace); svcErr == nil {
		clusterIPs = cloneStringMap(svcInv.clusterIPs)
		protocols = cloneStringMap(svcInv.protocols)
	} else {
		clusterIPs = map[string]string{}
		protocols = map[string]string{}
	}

	ipToService := make(map[string]string, len(clusterIPs)+len(podIPs))
	for ip, svc := range clusterIPs {
		ipToService[ip] = svc
	}
	for ip, svc := range podIPs {
		ipToService[ip] = svc
	}

	return NamespaceInventory{
		Pods:              pods,
		PodIPs:            podIPs,
		ServiceClusterIPs: clusterIPs,
		ServiceProtocols:  protocols,
		IPToService:       ipToService,
	}, nil
}
