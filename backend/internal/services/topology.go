package services

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/kubevision/backend/internal/clients/k8s"
	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/models"
)

type TopologyService struct {
	k8sClient  k8s.Inventory
	promClient prometheus.MetricsReader
}

func NewTopologyService(k8sClient k8s.Inventory, promClient prometheus.MetricsReader) *TopologyService {
	if isNilValue(k8sClient) {
		k8sClient = nil
	}
	if isNilValue(promClient) {
		promClient = nil
	}
	return &TopologyService{
		k8sClient:  k8sClient,
		promClient: promClient,
	}
}

func (s *TopologyService) GetTopology(ctx context.Context, namespace, window string) (*models.Topology, error) {
	if window == "" {
		window = models.DefaultWindow
	}

	inv, err := s.k8sClient.GetNamespaceInventory(ctx, namespace)
	if err != nil {
		return nil, fmt.Errorf("failed to get namespace inventory: %w", err)
	}

	nodeMap := make(map[string]models.Node)
	for _, pod := range inv.Pods {
		svcName := k8s.PodWorkloadName(pod)
		if _, exists := nodeMap[svcName]; !exists {
			proto := inv.ServiceProtocols[svcName]
			if proto == "" {
				proto = "TCP"
			}
			nodeMap[svcName] = models.Node{
				ID:        svcName,
				Label:     svcName,
				Type:      "service",
				Namespace: namespace,
				Protocol:  proto,
			}
		}
	}

	edges, serverLatencies, err := s.buildEdges(ctx, namespace, window, inv.IPToService, inv.ServiceProtocols, nodeMap)
	if err != nil {
		slog.Warn("topology edge construction failed", "namespace", namespace, "window", window, "error", err)
		edges = []models.Edge{}
		serverLatencies = map[string]float64{}
	}

	nodes := make([]models.Node, 0, len(nodeMap))
	for _, node := range nodeMap {
		nodes = append(nodes, AggregateNodeFromEdges(node, edges, serverLatencies))
	}

	return &models.Topology{Nodes: nodes, Edges: edges}, nil
}
