package k8s

import (
	"context"
	"fmt"
	"maps"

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
	GetDeploymentRollouts(ctx context.Context, namespace, service string) ([]models.DeploymentRollout, error)
}

// NamespaceInventory holds a consolidated snapshot of a namespace's pods,
// service protocols, and IP-to-workload mappings from a single Pods+Services read.
type NamespaceInventory struct {
	Pods             []models.PodInfo
	ServiceProtocols map[string]string
	IPToService      map[string]string
}

type serviceInventory struct {
	clusterIPs map[string]string
	protocols  map[string]string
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
		c.svcCache = newServiceCache()
	}
	return c.svcCache.GetOrLoad(ctx, namespace, podsCacheTTL, func(loadCtx context.Context) (serviceInventory, error) {
		reqCtx, cancel := c.ctx(loadCtx)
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
	return maps.Clone(src)
}

// GetNamespaceInventory loads pods and services for a namespace using a single
// cached Pods list and a single cached Services list.
func (c *Client) GetNamespaceInventory(ctx context.Context, namespace string) (NamespaceInventory, error) {
	pods, err := c.GetPods(ctx, namespace)
	if err != nil {
		return NamespaceInventory{}, err
	}

	var clusterIPs map[string]string
	protocols := map[string]string{}
	if svcInv, svcErr := c.getServiceInventory(ctx, namespace); svcErr == nil {
		clusterIPs = svcInv.clusterIPs
		protocols = cloneStringMap(svcInv.protocols)
	}

	ipToService := make(map[string]string, len(clusterIPs)+len(pods))
	maps.Copy(ipToService, clusterIPs)
	for _, pod := range pods {
		if pod.IP != "" {
			ipToService[pod.IP] = PodWorkloadName(pod)
		}
	}

	return NamespaceInventory{
		Pods:             pods,
		ServiceProtocols: protocols,
		IPToService:      ipToService,
	}, nil
}
