import React, { useState, useEffect, useMemo, useCallback, useRef } from 'react';
import dagre from '@dagrejs/dagre';
import {
  ReactFlow,
  MiniMap,
  Controls,
  ControlButton,
  Panel,
  Background,
  useNodesState,
  useEdgesState,
  MarkerType,
  Node as FlowNode,
  Edge as FlowEdge,
  type NodeChange,
} from '@xyflow/react';
import { useApp } from '../../context/useApp';
import { usePolledResource } from '../../hooks/usePolledResource';
import { api } from '../../services/api';
import { analyzeTopologyCascade, type TopologyCascade } from '../../lib/topologyCascade';
import { toEpochSecondsRange } from '../../lib/urlState';
import type { MetricSource } from '../../types/api';
import { formatBytesRate, formatErrorRate } from '../../lib/format';
import { resolveThresholds } from '../../lib/thresholds';
import { ServiceNode } from './ServiceNode';
import { NodeDetailPanel } from './NodeDetailPanel';
import { EdgeDetailPanel, type EdgeDetailData } from './EdgeDetailPanel';
import { LoadingSpinner } from '../common/LoadingSpinner';
import { EmptyState } from '../common/EmptyState';
import { ToggleButton } from '../common/ToggleButton';
import {
  Search,
  Zap,
  AlertTriangle,
  X,
  Lock,
  Unlock,
  Filter,
  RotateCcw,
} from 'lucide-react';

// Dagre layered layout with responsive direction and viewport-adaptive spacing.
// Automatically chooses horizontal (LR) or vertical (TB) based on container
// aspect ratio, scales spacing by zoom, and wraps isolated/orphan nodes into
// responsive grid rows under the main graph.
interface LayoutOptions {
  containerWidth?: number;
  containerHeight?: number;
  zoom?: number;
  direction?: 'LR' | 'TB' | 'auto';
}

function computeLayoutMap(
  ids: string[],
  conns: { source: string; target: string }[],
  options?: LayoutOptions,
  NODE_W = 264,
  NODE_H = 108
): { positions: Map<string, { x: number; y: number }>; direction: 'LR' | 'TB' } {
  const width = options?.containerWidth ?? (typeof window !== 'undefined' ? window.innerWidth : 1200);
  const height = options?.containerHeight ?? (typeof window !== 'undefined' ? window.innerHeight : 800);
  const zoom = Math.min(1.8, Math.max(0.35, options?.zoom ?? 1));

  // Determine direction:
  // Auto picks 'TB' if container is taller than wide (aspect ratio < 1.05) or narrow (< 850px), else 'LR'
  let direction: 'LR' | 'TB';
  if (options?.direction && options.direction !== 'auto') {
    direction = options.direction;
  } else {
    direction = (height > width * 0.95 || width < 850) ? 'TB' : 'LR';
  }

  // Adaptive spacing scaled by viewport size & zoom; give LR generous rank
  // separation so edge metric pills sit between columns instead of under nodes.
  const zoomScale = 0.85 + 0.15 * Math.min(1.5, Math.max(0.6, zoom));
  const nodesep = Math.round((direction === 'LR' ? 58 : 64) * zoomScale);
  const ranksep = Math.round((direction === 'LR' ? 176 : 96) * zoomScale);

  const g = new dagre.graphlib.Graph();
  g.setGraph({
    rankdir: direction,
    nodesep,
    ranksep,
    edgesep: 24,
    marginx: 36,
    marginy: 36,
  });
  g.setDefaultEdgeLabel(() => ({}));

  ids.forEach((id) => g.setNode(id, { width: NODE_W, height: NODE_H }));
  conns.forEach((c) => {
    if (g.hasNode(c.source) && g.hasNode(c.target)) {
      g.setEdge(c.source, c.target);
    }
  });
  dagre.layout(g);

  const connected = new Set<string>();
  conns.forEach((c) => {
    connected.add(c.source);
    connected.add(c.target);
  });
  const orphans = ids.filter((id) => !connected.has(id));

  let mainMinX = Infinity;
  let mainMaxX = -Infinity;
  let mainMinY = Infinity;
  let mainMaxY = -Infinity;

  ids.forEach((id) => {
    if (connected.has(id)) {
      const p = g.node(id);
      if (p) {
        mainMinX = Math.min(mainMinX, p.x - NODE_W / 2);
        mainMaxX = Math.max(mainMaxX, p.x + NODE_W / 2);
        mainMinY = Math.min(mainMinY, p.y - NODE_H / 2);
        mainMaxY = Math.max(mainMaxY, p.y + NODE_H / 2);
      }
    }
  });

  if (mainMinX === Infinity) {
    mainMinX = 36;
    mainMaxX = 36 + NODE_W;
    mainMinY = 36;
    mainMaxY = 36 + NODE_H;
  }

  const positions = new Map<string, { x: number; y: number }>();
  ids.forEach((id) => {
    const p = g.node(id);
    positions.set(id, { x: (p?.x ?? 0) - NODE_W / 2, y: (p?.y ?? 0) - NODE_H / 2 });
  });

  // Responsive Grid for Isolated / Orphan Nodes:
  // Instead of an infinite horizontal line, wrap orphans into grid rows that
  // fit within the available width of the main graph or viewport.
  if (orphans.length > 0) {
    const orphanGapX = 24;
    const orphanGapY = 24;
    const slotW = NODE_W + orphanGapX;
    const slotH = NODE_H + orphanGapY;

    const effectiveContainerWidth = width / zoom;
    const targetWidth = Math.max(mainMaxX - mainMinX, Math.min(effectiveContainerWidth * 0.9, slotW * 4));
    const maxCols = Math.max(1, Math.min(orphans.length, Math.floor((targetWidth + orphanGapX) / slotW)));

    const orphanStartY = mainMaxY + 72;
    const orphanStartX = mainMinX;

    orphans.forEach((id, i) => {
      const col = i % maxCols;
      const row = Math.floor(i / maxCols);
      positions.set(id, {
        x: orphanStartX + col * slotW,
        y: orphanStartY + row * slotH,
      });
    });
  }

  return { positions, direction };
}

const nodeTypes: any = {
  serviceNode: ServiceNode,
};

type EdgeMetricMode = 'default' | 'rate' | 'latency' | 'errors' | 'throughput';

export const DependencyGraph: React.FC = () => {
  const { activeNamespace, timeWindow, customRange, refreshCount, config, openTraces } = useApp();
  const {
    errorRateWarning: errorWarningThreshold,
    latencyWarning: latencyWarningThreshold,
  } = resolveThresholds(config?.thresholds);
  const showProtocolStats = config?.display.showProtocolStats ?? true;
  const showAnnotations = config?.display.showAnnotations ?? true;
  const [nodes, setNodes, onNodesChange] = useNodesState<any>([]);
  const [edges, setEdges, onEdgesChange] = useEdgesState<any>([]);
  const [selectedNodeId, setSelectedNodeId] = useState<string | null>(null);
  const [selectedEdgeId, setSelectedEdgeId] = useState<string | null>(null);
  const [cascade, setCascade] = useState<TopologyCascade | null>(null);
  const [isolatedFlowOrigin, setIsolatedFlowOrigin] = useState<string | null>(null);
  const [hoveredId, setHoveredId] = useState<string | null>(null);
  const [filterQuery, setFilterQuery] = useState<string>('');
  const [protocolFilter, setProtocolFilter] = useState<string>('all');
  const [failingOnly, setFailingOnly] = useState<boolean>(false);
  const [hideExternal, setHideExternal] = useState<boolean>(false);
  const [hideIsolated, setHideIsolated] = useState<boolean>(false);
  const [edgeMetric, setEdgeMetric] = useState<EdgeMetricMode>('default');
  // Edge traffic animation: respect prefers-reduced-motion by default; user toggle overrides.
  const [showTrafficAnim, setShowTrafficAnim] = useState<boolean>(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return true;
    return !window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  });
  const [layoutLocked, setLayoutLocked] = useState<boolean>(false);
  const containerRef = useRef<HTMLDivElement>(null);
  const flowInstanceRef = useRef<any>(null);
  // Layout stability across refreshes: the structure key decides when the
  // graph may re-layout, and the ref carries the live LR/TB choice into the
  // fetch callback without making it a dependency.
  const structureKeyRef = useRef<string | null>(null);
  const layoutDirectionRef = useRef<'LR' | 'TB'>('LR');

  const getContainerSize = useCallback(() => {
    if (containerRef.current) {
      const { clientWidth, clientHeight } = containerRef.current;
      if (clientWidth > 0 && clientHeight > 0) {
        return { width: clientWidth, height: clientHeight };
      }
    }
    return {
      width: typeof window !== 'undefined' ? window.innerWidth : 1200,
      height: typeof window !== 'undefined' ? window.innerHeight : 800,
    };
  }, []);

  const { loading, error, reload: fetchTopologyData } = usePolledResource<boolean>(
    async (signal) => {
      const rangeBounds = toEpochSecondsRange(customRange);
      const [topoData, servicesData] = await Promise.all([
        api.getTopology(activeNamespace, timeWindow, signal, rangeBounds),
        api.getServices(activeNamespace, timeWindow, signal, rangeBounds),
      ]);
      if (signal.aborted) return false;
      const serviceMap = new Map(servicesData.map((s) => [s.name, s]));

      const rawNodes = topoData.nodes || [];
      const rawEdges = topoData.edges || [];
      // Attribute on the same effective values the nodes render with: the
      // topology payload omits a zero rate, so a node can still show an error
      // rate sourced from the services endpoint. Analysing only the raw nodes
      // made the strip undercount the failing services the badges displayed.
      const effectiveNodes = rawNodes.map((node) => ({
        ...node,
        errorRate: node.errorRate ?? serviceMap.get(node.id)?.errorRate,
      }));
      const cascadeInfo = analyzeTopologyCascade(effectiveNodes, rawEdges);
      setCascade(cascadeInfo);
      setIsolatedFlowOrigin((prev) =>
        prev && cascadeInfo.flows.some((flow) => flow.origin === prev) ? prev : null
      );

        // A refresh must not reshuffle the graph: layout (and the auto
        // LR/TB choice) recompute only when the node/edge STRUCTURE changes.
        // Pure metric updates keep every node exactly where it was — including
        // anywhere the user dragged it.
        const structureKey = JSON.stringify([
          ...rawNodes.map((n) => n.id).sort(),
          ...rawEdges.map((e) => `${e.source}->${e.target}`).sort(),
        ]);
        const structureChanged = structureKey !== structureKeyRef.current;

        // Layout: responsive adaptive dagre layout based on container dimensions
        let positions = new Map<string, { x: number; y: number }>();
        if (structureChanged) {
          structureKeyRef.current = structureKey;
          const { width, height } = getContainerSize();
          const layout = computeLayoutMap(
            rawNodes.map((n) => n.id),
            rawEdges.map((e) => ({ source: e.source, target: e.target })),
            { containerWidth: width, containerHeight: height, zoom: 1, direction: 'auto' }
          );
          positions = layout.positions;
          layoutDirectionRef.current = layout.direction;
        }

        // Isolated services (no peer telemetry) are moved out of the flow
        // columns by computeLayoutMap — a disconnected node mid-column reads
        // as a layout bug.
        const incomingSet = new Set(rawEdges.map((e) => e.target));
        const outgoingSet = new Set(rawEdges.map((e) => e.source));

        const flowNodes: FlowNode[] = rawNodes.map((node) => {
          const svc = serviceMap.get(node.id);
          const pos = positions.get(node.id) ?? { x: 0, y: 0 };
          const isEgress =
            node.type === 'external' &&
            (node.label === 'outgoing' || node.id === 'external:outgoing' || node.label.includes('outgoing'));
          const directionRole: 'service' | 'client' | 'egress' = isEgress
            ? 'egress'
            : !incomingSet.has(node.id) && outgoingSet.has(node.id)
              ? 'client'
              : 'service';

          // Never coalesce an absent value to 0: undefined means "not measured"
          // and must stay distinguishable from a measured zero on the card.
          const rate = node.rate || svc?.rate || undefined;
          const rateSource: MetricSource | undefined = node.rate
            ? node.rateSource
            : rate
              ? (svc?.rateSource ?? 'metrics')
              : undefined;
          const latencyP95 = node.latencyP95 || svc?.latencyP95 || undefined;
          const latencySource: MetricSource | undefined = node.latencyP95
            ? node.latencySource
            : latencyP95
              ? (svc?.latencySource ?? 'metrics')
              : undefined;

          return {
            id: node.id,
            type: 'serviceNode',
            position: { x: pos.x, y: pos.y },
            ariaLabel: `${node.label || node.id}${isEgress ? ' egress' : ''} service, status ${svc?.status || 'Running'}${rate !== undefined ? `, ${rate.toFixed(1)} requests per second` : ''}${node.errorRate ? `, ${(node.errorRate * 100).toFixed(1)}% error rate` : ''}${latencyP95 ? `, ${(latencyP95 * 1000).toFixed(1)} ms p95 latency` : ''}`,
            data: {
              label: node.label || node.id,
              type: node.type,
              directionRole,
              layoutDirection: layoutDirectionRef.current,
              namespace: node.namespace || activeNamespace,
              language: node.language || svc?.language,
              rate,
              errorRate: node.errorRate ?? svc?.errorRate ?? undefined,
              latencyP95,
              bytesRate: node.bytesRate,
              rateSource,
              latencySource,
              errorRole: cascadeInfo.roles.get(node.id),
              errorCause: cascadeInfo.cause.get(node.id),
              errorCauses: cascadeInfo.causes.get(node.id),
              onFocusCause: cascadeInfo.cause.get(node.id)
                ? () => setSelectedNodeId(cascadeInfo.cause.get(node.id)!)
                : undefined,
              onFailingTraces:
                node.type === 'service'
                  ? () => openTraces({ service: node.id, status: 'error' })
                  : undefined,
              replicas: svc?.replicas,
              ready: svc?.ready,
              latencyWarningThreshold,
              showAnnotations,
            },
          };
        });

        const flowEdges: FlowEdge[] = rawEdges.map((edge) => {
          const edgeErrorRate = edge.errorRate || 0;
          const hasErrors = edgeErrorRate > 0;
          // The edge that lands on the origin is the failing call itself; the ones
          // that merely carry someone else's error outward are drawn subordinate.
          const isCauseEdge = hasErrors && cascadeInfo.roles.get(edge.target) === 'origin';
          const strokeColor = isCauseEdge
            ? 'var(--color-rose-500)'
            : hasErrors
              ? 'var(--color-rose-400)'
              : 'var(--color-cyan-500)';

          const compactParts: string[] = [];
          if (edge.rate && edge.rate > 0) {
            compactParts.push(`${edge.rate.toFixed(1)}/s${edge.rateSource === 'estimated' ? ' est.' : ''}`);
          }
          if (edge.latencyP95 && edge.latencyP95 > 0) compactParts.push(`${(edge.latencyP95 * 1000).toFixed(1)}ms`);
          if (edge.errorRate && edge.errorRate > 0) compactParts.push(`${(edge.errorRate * 100).toFixed(1)}% err`);
          const compactLabel = compactParts.join(' · ') || (showProtocolStats && edge.protocol ? edge.protocol : '');

          const fullParts: string[] = [];
          if (showProtocolStats && edge.protocol) fullParts.push(edge.protocol);
          // "(est.)" flags a rate inferred from a peer's traffic rather than
          // observed on this link - it must not read as measured.
          if (edge.rate && edge.rate > 0) {
            fullParts.push(`${edge.rate.toFixed(1)} req/s${edge.rateSource === 'estimated' ? ' (est.)' : ''}`);
          }
          if (edge.latencyP95 && edge.latencyP95 > 0) fullParts.push(`${(edge.latencyP95 * 1000).toFixed(1)}ms`);
          if (edge.bytesRate && edge.bytesRate > 0) fullParts.push(formatBytesRate(edge.bytesRate));
          if (edge.errorRate && edge.errorRate > 0) fullParts.push(`${(edge.errorRate * 100).toFixed(1)}% err`);
          const fullLabel = fullParts.join(' • ');

          return {
            id: edge.id,
            source: edge.source,
            target: edge.target,
            sourceHandle: layoutDirectionRef.current === 'LR' ? 'source-right' : 'source-bottom',
            targetHandle: layoutDirectionRef.current === 'LR' ? 'target-left' : 'target-top',
            style: {
              stroke: strokeColor,
              strokeWidth: isCauseEdge ? 2.5 : hasErrors ? 2 : 1.8,
            },
            // Idle edges show a compact rate/latency summary; hover/focus reveals full protocol/throughput details.
            label: compactLabel,
            labelStyle: {
              fill: hasErrors ? 'var(--color-rose-300)' : 'var(--color-cyan-400)',
              fontSize: 10,
              fontFamily: 'var(--font-mono)',
              fontWeight: 500,
            },
            labelBgStyle: {
              fill: 'var(--color-slate-950)',
              fillOpacity: 0.92,
              stroke: hasErrors ? 'var(--color-rose-500)' : 'var(--color-slate-800)',
              strokeWidth: 1,
            },
            labelBgPadding: [5, 2],
            labelBgBorderRadius: 4,
            markerEnd: {
              type: MarkerType.ArrowClosed,
              width: 14,
              height: 14,
              color: strokeColor,
            },
            // Kept off React Flow's schema — display-layer metadata for the
            // hover/selection/animation logic in displayedEdges.
            _label: fullLabel || compactLabel,
            _compactLabel: compactLabel,
            _protocol: (edge.protocol || '').trim(),
            _rate: edge.rate,
            _latencyP95: edge.latencyP95,
            _bytesRate: edge.bytesRate,
            _rateSource: edge.rateSource,
            _latencySource: edge.latencySource,
            _rpcServices: edge.rpcServices,
            _serverAddresses: edge.serverAddresses,
            _hasErrors: hasErrors,
            _errorRate: edge.errorRate || 0,
            _hasRate: (edge.rate || 0) > 0,
          } as any;
        });

        // Merge instead of replace: fresh metrics land on the SAME node objects
        // (positions preserved — including user drags — when structure unchanged).
        setNodes((prev: any[]) => {
          const prevById = new Map(prev.map((n) => [n.id, n]));
          return flowNodes.map((fn) => {
            const prevNode = prevById.get(fn.id);
            const position = positions.get(fn.id) ?? prevNode?.position ?? fn.position;
            return prevNode ? { ...fn, position } : fn;
          });
        });
        setEdges(flowEdges);
        if (structureChanged) {
          setTimeout(() => {
            flowInstanceRef.current?.fitView({ padding: 0.15, maxZoom: 1, duration: 350 });
          }, 50);
        }
        return true;
    },
    {
      initialData: false,
      refreshCount,
      deps: [
        activeNamespace,
        timeWindow,
        customRange,
        setNodes,
        setEdges,
        getContainerSize,
        latencyWarningThreshold,
        showProtocolStats,
        showAnnotations,
        openTraces,
      ],
    },
  );

  const handleRetry = () => {
    void fetchTopologyData();
  };

  const onNodeClick = (_: React.MouseEvent, node: FlowNode) => {
    setSelectedNodeId(node.id);
  };

  const hadSearchRef = useRef(false);
  const searchFocus = useMemo(() => {
    const query = filterQuery.trim().toLowerCase();
    if (!query) return null;
    const matched = nodes.filter((node) => {
      const label = ((node.data as any)?.label || '').toLowerCase();
      return node.id.toLowerCase().includes(query) || label.includes(query);
    });
    // Prefer exact match, then prefix match, then shorter/alphabetical name.
    const sorted = [...matched].sort((a, b) => {
      const al = ((a.data as any)?.label || a.id).toLowerCase();
      const bl = ((b.data as any)?.label || b.id).toLowerCase();
      const aExact = al === query ? 0 : al.startsWith(query) ? 1 : 2;
      const bExact = bl === query ? 0 : bl.startsWith(query) ? 1 : 2;
      return aExact - bExact || al.length - bl.length || al.localeCompare(bl);
    });
    const matchedIds = new Set(matched.map((n) => n.id));
    const focusIds = new Set(matchedIds);
    edges.forEach((e: any) => {
      if (matchedIds.has(e.source)) focusIds.add(e.target);
      if (matchedIds.has(e.target)) focusIds.add(e.source);
    });
    return { matchedIds, focusIds, bestMatchId: sorted[0]?.id ?? null };
  }, [nodes, edges, filterQuery]);

  // Center the matched service and its 1-hop neighborhood while searching;
  // restore the overview only after a non-empty search is cleared.
  useEffect(() => {
    const instance = flowInstanceRef.current;
    if (!instance) return;
    if (searchFocus) {
      hadSearchRef.current = true;
      if (searchFocus.focusIds.size === 0) return;
      const timer = setTimeout(() => {
        instance.fitView({
          nodes: Array.from(searchFocus.focusIds).map((id) => ({ id })),
          padding: 0.28,
          maxZoom: 1.05,
          duration: 250,
        });
      }, 150);
      return () => clearTimeout(timer);
    }
    if (hadSearchRef.current) {
      hadSearchRef.current = false;
      const timer = setTimeout(() => {
        instance.fitView({ padding: 0.15, maxZoom: 1, duration: 250 });
      }, 50);
      return () => clearTimeout(timer);
    }
  }, [searchFocus]);

  useEffect(() => {
    if (!isolatedFlowOrigin && !selectedEdgeId) return;
    if (selectedNodeId) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        if (selectedEdgeId) setSelectedEdgeId(null);
        else if (isolatedFlowOrigin) setIsolatedFlowOrigin(null);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [isolatedFlowOrigin, selectedNodeId, selectedEdgeId]);

  const availableProtocols = useMemo(() => {
    const protos = new Set<string>();
    edges.forEach((e: any) => {
      if (e._protocol) protos.add(String(e._protocol).toLowerCase());
    });
    return Array.from(protos).sort();
  }, [edges]);

  const selectedEdge = useMemo<EdgeDetailData | null>(() => {
    if (!selectedEdgeId) return null;
    const found = edges.find((e: any) => e.id === selectedEdgeId);
    if (!found) return null;
    return {
      id: found.id,
      source: found.source,
      target: found.target,
      protocol: found._protocol || undefined,
      rate: found._rate,
      errorRate: found._errorRate,
      latencyP95: found._latencyP95,
      bytesRate: found._bytesRate,
      rateSource: found._rateSource,
      latencySource: found._latencySource,
      rpcServices: found._rpcServices,
      serverAddresses: found._serverAddresses,
    };
  }, [edges, selectedEdgeId]);

  useEffect(() => {
    if (selectedEdgeId && !edges.some((e: any) => e.id === selectedEdgeId)) {
      setSelectedEdgeId(null);
    }
  }, [edges, selectedEdgeId]);

  const hasActiveFilters =
    protocolFilter !== 'all' ||
    failingOnly ||
    hideExternal ||
    hideIsolated ||
    edgeMetric !== 'default';

  const resetToolbarFilters = useCallback(() => {
    setProtocolFilter('all');
    setFailingOnly(false);
    setHideExternal(false);
    setHideIsolated(false);
    setEdgeMetric('default');
  }, []);

  const activeFlow = useMemo(() => {
    if (!cascade || cascade.flows.length === 0) return null;
    if (isolatedFlowOrigin) {
      return cascade.flows.find((flow) => flow.origin === isolatedFlowOrigin) ?? cascade.flows[0];
    }
    return cascade.flows[0];
  }, [cascade, isolatedFlowOrigin]);

  const isolatedHighlight = useMemo(() => {
    if (!isolatedFlowOrigin || !activeFlow || activeFlow.origin !== isolatedFlowOrigin) return null;
    const nodeIds = new Set(activeFlow.path);
    const hopKeys = new Set<string>();
    for (let i = 0; i < activeFlow.path.length - 1; i += 1) {
      hopKeys.add(`${activeFlow.path[i]}->${activeFlow.path[i + 1]}`);
    }
    return { nodeIds, hopKeys };
  }, [isolatedFlowOrigin, activeFlow]);

  // Focus precedence: hover > isolated error flow > search match neighborhood > selected node.
  const activeId = hoveredId ?? (isolatedHighlight || searchFocus ? null : selectedNodeId);
  const neighborIds = useMemo(() => {
    if (!activeId) return null;
    const s = new Set<string>([activeId]);
    edges.forEach((e: any) => {
      if (e.source === activeId) s.add(e.target);
      if (e.target === activeId) s.add(e.source);
    });
    return s;
  }, [activeId, edges]);

  const filterVisibility = useMemo(() => {
    const hiddenNodeIds = new Set<string>();
    if (hideExternal) {
      nodes.forEach((n: any) => {
        if (n.data?.type === 'external' || String(n.id).startsWith('external:')) {
          hiddenNodeIds.add(n.id);
        }
      });
    }

    const filteredEdgesList = edges.filter((e: any) => {
      if (hiddenNodeIds.has(e.source) || hiddenNodeIds.has(e.target)) return false;
      if (protocolFilter !== 'all' && String(e._protocol || '').toLowerCase() !== protocolFilter) {
        return false;
      }
      if (failingOnly && !e._hasErrors && (e._errorRate || 0) <= errorWarningThreshold) {
        return false;
      }
      return true;
    });
    const visibleEdgeIds = new Set(filteredEdgesList.map((e: any) => e.id));
    const connectedIds = new Set<string>();
    filteredEdgesList.forEach((e: any) => {
      connectedIds.add(e.source);
      connectedIds.add(e.target);
    });

    nodes.forEach((n: any) => {
      if (hiddenNodeIds.has(n.id)) return;
      const anyIncidentEdgeInRaw = edges.some((e: any) => e.source === n.id || e.target === n.id);
      if (hideIsolated && !anyIncidentEdgeInRaw) {
        hiddenNodeIds.add(n.id);
        return;
      }
      if ((failingOnly || protocolFilter !== 'all') && !connectedIds.has(n.id) && n.id !== selectedNodeId) {
        hiddenNodeIds.add(n.id);
      }
    });

    return { hiddenNodeIds, visibleEdgeIds };
  }, [nodes, edges, hideExternal, hideIsolated, protocolFilter, failingOnly, errorWarningThreshold, selectedNodeId]);

  const displayedNodes = useMemo(() => {
    return nodes.map((n: any) => {
      const hidden = filterVisibility.hiddenNodeIds.has(n.id);
      let opacity = 1;
      if (neighborIds) {
        opacity = neighborIds.has(n.id) ? 1 : 0.3;
      } else if (selectedEdge) {
        opacity = n.id === selectedEdge.source || n.id === selectedEdge.target ? 1 : 0.25;
      } else if (isolatedHighlight) {
        opacity = isolatedHighlight.nodeIds.has(n.id) ? 1 : 0.22;
      } else if (searchFocus) {
        opacity = searchFocus.focusIds.has(n.id) ? 1 : 0.2;
      }
      return {
        ...n,
        hidden,
        style: { ...(n.style || {}), opacity },
      };
    });
  }, [nodes, filterVisibility.hiddenNodeIds, neighborIds, selectedEdge, isolatedHighlight, searchFocus]);

  const formatMetricLabel = useCallback(
    (e: any) => {
      if (edgeMetric === 'rate') {
        return e._rate && e._rate > 0
          ? `${e._rate.toFixed(1)}/s${e._rateSource === 'estimated' ? ' est.' : ''}`
          : '—';
      }
      if (edgeMetric === 'latency') {
        return e._latencyP95 && e._latencyP95 > 0 ? `${(e._latencyP95 * 1000).toFixed(1)}ms` : '—';
      }
      if (edgeMetric === 'errors') {
        return `${((e._errorRate || 0) * 100).toFixed(1)}% err`;
      }
      if (edgeMetric === 'throughput') {
        return e._bytesRate && e._bytesRate > 0 ? formatBytesRate(e._bytesRate) : '—';
      }
      return e._compactLabel;
    },
    [edgeMetric],
  );

  const displayedEdges = useMemo(() => {
    const stripLabel = (e: any) => ({
      ...e,
      label: undefined,
      labelStyle: undefined,
      labelBgStyle: undefined,
    });
    return edges.map((e: any) => {
      const hidden = !filterVisibility.visibleEdgeIds.has(e.id);
      const animated = showTrafficAnim && Boolean(e._hasRate);
      const metricLabel = formatMetricLabel(e);

      if (selectedEdge) {
        const isSelected = e.id === selectedEdge.id;
        if (!isSelected) {
          return {
            ...stripLabel(e),
            hidden,
            animated,
            style: { ...(e.style || {}), opacity: 0.08 },
          };
        }
        return {
          ...e,
          hidden,
          animated,
          label: e._label || metricLabel,
          style: { ...(e.style || {}), strokeWidth: 3.2, opacity: 1 },
        };
      }
      if (activeId) {
        const keep = e.source === activeId || e.target === activeId;
        if (!keep) {
          return { ...stripLabel(e), hidden, animated, style: { ...(e.style || {}), opacity: 0.06 } };
        }
        return { ...e, hidden, animated, label: e._label ?? metricLabel };
      }
      if (isolatedHighlight) {
        const keep = isolatedHighlight.hopKeys.has(`${e.source}->${e.target}`);
        if (!keep) {
          return { ...stripLabel(e), hidden, animated, style: { ...(e.style || {}), opacity: 0.06 } };
        }
        return { ...e, hidden, animated, label: e._label ?? metricLabel };
      }
      if (searchFocus) {
        const keep = searchFocus.matchedIds.has(e.source) || searchFocus.matchedIds.has(e.target);
        if (!keep) {
          return { ...stripLabel(e), hidden, animated, style: { ...(e.style || {}), opacity: 0.06 } };
        }
        return { ...e, hidden, animated, label: e._label ?? metricLabel };
      }
      return { ...e, hidden, animated, label: metricLabel };
    });
  }, [
    edges,
    filterVisibility.visibleEdgeIds,
    selectedEdge,
    activeId,
    isolatedHighlight,
    searchFocus,
    showTrafficAnim,
    formatMetricLabel,
  ]);

  const selectedNode = useMemo(
    () => (selectedNodeId ? nodes.find((node) => node.id === selectedNodeId) ?? null : null),
    [nodes, selectedNodeId]
  );
  const handleCloseDetail = useCallback(() => {
    setSelectedNodeId(null);
    setSelectedEdgeId(null);
    setNodes((nds) => nds.map((n) => (n.selected ? { ...n, selected: false } : n)));
  }, [setNodes]);

  const handleNodesChange = useCallback(
    (changes: NodeChange<FlowNode>[]) => {
      onNodesChange(changes);
      for (const change of changes) {
        if (change.type === 'select' && change.selected) {
          setSelectedEdgeId(null);
          setSelectedNodeId(change.id);
          return;
        }
      }
    },
    [onNodesChange],
  );

  const orphanCount = useMemo(
    () => nodes.filter((n: any) => !edges.some((e: any) => e.source === n.id || e.target === n.id)).length,
    [nodes, edges]
  );

  if (loading && nodes.length === 0) {
    return (
      <div className="flex-1 flex items-center justify-center">
        <LoadingSpinner message="Loading topology…" size="lg" />
      </div>
    );
  }

  if (error && nodes.length === 0) {
    return (
      <div className="p-8">
        <EmptyState
          title="Could not load topology"
          description={error}
          actionText="Retry"
          onAction={handleRetry}
        />
      </div>
    );
  }

  return (
    <div className="relative w-full flex-1 min-h-0 bg-slate-950 overflow-hidden flex flex-col">
      {/* Stacked Top-Left Overlays: constrain width away from the right-4 w-96
          NodeDetailPanel when open so neither toolbar nor cascade strip slides under it. */}
      <div
        className={`absolute top-3 left-4 z-20 flex flex-col items-start gap-2 pointer-events-none ${
          selectedNode || selectedEdge
            ? 'max-w-[calc(100%-2rem)] sm:max-w-[min(60rem,calc(100%-27rem))]'
            : 'max-w-[min(60rem,calc(100%-2rem))]'
        }`}
      >
        {/* Top Overlay Controls Bar */}
        <div className="pointer-events-auto flex flex-wrap items-center gap-2.5 max-w-full">
          {/* Focus search: highlights matched service + connected callers/callees/edges */}
          <div className="relative">
            <Search className="w-3.5 h-3.5 absolute left-3 top-1/2 -translate-y-1/2 text-slate-400" />
            <input
              id="topology-service-search"
              name="topologySearch"
              type="text"
              placeholder="Focus service..."
              aria-label="Focus service and its dependencies in topology"
              title="Highlight matching service and its connected edges (Enter opens details)"
              value={filterQuery}
              onChange={(e) => setFilterQuery(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && searchFocus?.bestMatchId) {
                  setIsolatedFlowOrigin(null);
                  setSelectedNodeId(searchFocus.bestMatchId);
                } else if (e.key === 'Escape' && filterQuery) {
                  e.stopPropagation();
                  setFilterQuery('');
                }
              }}
              className={`w-56 pl-8 ${filterQuery ? 'pr-14' : 'pr-3'} py-1.5 rounded-md bg-slate-900/90 border border-slate-700/80 text-xs text-slate-200 placeholder:text-slate-400 focus:border-cyan-500 font-mono`}
            />
            {searchFocus && (
              <>
                <span
                  role="status"
                  aria-live="polite"
                  className={`absolute right-8 top-1/2 -translate-y-1/2 text-[10px] tabular-nums font-mono ${
                    searchFocus.matchedIds.size === 0 ? 'text-rose-400' : 'text-cyan-300'
                  }`}
                  title={`${searchFocus.matchedIds.size} matching service${searchFocus.matchedIds.size === 1 ? '' : 's'}`}
                >
                  {searchFocus.matchedIds.size}
                  <span className="sr-only"> matching services</span>
                </span>
                <button
                  type="button"
                  onClick={() => setFilterQuery('')}
                  aria-label="Clear topology search"
                  className="absolute right-1 top-1/2 -translate-y-1/2 min-w-[24px] min-h-[24px] inline-flex items-center justify-center text-slate-400 hover:text-slate-200 rounded-sm"
                >
                  <X className="w-3 h-3" />
                </button>
              </>
            )}
          </div>

          {/* Legend — every visual encoding explained (Kiali practice) */}
          <div className="hidden md:flex items-center gap-3 px-3 py-1.5 rounded-md bg-slate-900/80 border border-slate-700/70 text-[11px] font-mono">
            <div className="flex items-center gap-1.5">
              <span className="w-4 h-0 border-t-2 border-cyan-400" />
              <span className="text-slate-300">Live traffic</span>
            </div>
            <div className="flex items-center gap-1.5">
              <span className="w-4 h-0 border-t-2 border-rose-500" />
              <span className="text-slate-300">Errors</span>
            </div>
          </div>

          {/* Traffic animation: edges with measured rate animate; toggle switches motion off */}
          <button
            type="button"
            aria-pressed={showTrafficAnim}
            onClick={() => setShowTrafficAnim((v) => !v)}
            className={`btn-press flex items-center gap-1.5 px-2.5 py-1.5 min-h-[24px] rounded-md border text-[11px] font-mono cursor-pointer ${
              showTrafficAnim
                ? 'bg-cyan-500/15 border-cyan-500/40 text-cyan-300'
                : 'bg-slate-900/90 hover:bg-slate-800 border-slate-700/80 text-slate-300 hover:text-cyan-400'
            }`}
            title="Animate edges that carry a measured request rate"
          >
            <Zap className="w-3.5 h-3.5" />
            <span>{showTrafficAnim ? 'Traffic: On' : 'Traffic: Off'}</span>
          </button>

          {/* Protocol Filter */}
          <div className="flex items-center gap-1 rounded-md border border-slate-700/80 bg-slate-900/90 px-2 py-1 text-[11px] font-mono text-slate-300">
            <Filter className="w-3 h-3 text-slate-400" aria-hidden="true" />
            <select
              id="topology-protocol-filter"
              aria-label="Filter topology edges by protocol"
              value={protocolFilter}
              onChange={(e) => setProtocolFilter(e.target.value)}
              className="bg-transparent text-slate-200 focus:outline-none cursor-pointer"
            >
              <option value="all" className="bg-slate-900">All protocols</option>
              {availableProtocols.map((p) => (
                <option key={p} value={p} className="bg-slate-900">
                  {p.toUpperCase()}
                </option>
              ))}
            </select>
          </div>

          <ToggleButton
            pressed={failingOnly}
            onClick={() => setFailingOnly((v) => !v)}
            className={`btn-press flex items-center gap-1 px-2.5 py-1.5 min-h-[24px] rounded-md border text-[11px] font-mono cursor-pointer ${
              failingOnly
                ? 'bg-rose-500/15 border-rose-500/40 text-rose-300'
                : 'bg-slate-900/90 border-slate-700/80 text-slate-300 hover:text-white'
            }`}
            title="Show only failing edges and their endpoints"
          >
            <AlertTriangle className="w-3 h-3" aria-hidden="true" />
            <span>Failing only</span>
          </ToggleButton>

          <ToggleButton
            pressed={hideExternal}
            onClick={() => setHideExternal((v) => !v)}
            className={`btn-press px-2.5 py-1.5 min-h-[24px] rounded-md border text-[11px] font-mono cursor-pointer ${
              hideExternal
                ? 'bg-cyan-500/15 border-cyan-500/40 text-cyan-300'
                : 'bg-slate-900/90 border-slate-700/80 text-slate-300 hover:text-white'
            }`}
            title="Hide external egress targets"
          >
            Hide external
          </ToggleButton>

          <ToggleButton
            pressed={hideIsolated}
            onClick={() => setHideIsolated((v) => !v)}
            className={`btn-press px-2.5 py-1.5 min-h-[24px] rounded-md border text-[11px] font-mono cursor-pointer ${
              hideIsolated
                ? 'bg-cyan-500/15 border-cyan-500/40 text-cyan-300'
                : 'bg-slate-900/90 border-slate-700/80 text-slate-300 hover:text-white'
            }`}
            title="Hide isolated services with no active peer edges"
          >
            Hide isolated
          </ToggleButton>

          <select
            id="topology-edge-metric"
            aria-label="Select edge metric label"
            value={edgeMetric}
            onChange={(e) => setEdgeMetric(e.target.value as EdgeMetricMode)}
            className="min-h-7 rounded-md border border-slate-700/80 bg-slate-900/90 px-2 py-1 text-[11px] font-mono text-slate-200 focus:border-cyan-500 cursor-pointer"
            title="Choose which metric to display on edges"
          >
            <option value="default" className="bg-slate-900">Label: Summary</option>
            <option value="rate" className="bg-slate-900">Label: RPS</option>
            <option value="latency" className="bg-slate-900">Label: P95</option>
            <option value="errors" className="bg-slate-900">Label: Errors</option>
            <option value="throughput" className="bg-slate-900">Label: Throughput</option>
          </select>

          {hasActiveFilters && (
            <button
              type="button"
              onClick={resetToolbarFilters}
              className="inline-flex items-center gap-1 px-2 py-1.5 min-h-[24px] rounded-md border border-slate-700 bg-slate-900/90 text-[11px] font-mono text-cyan-300 hover:text-cyan-200 cursor-pointer"
              title="Reset topology filters and edge metric"
            >
              <RotateCcw className="w-3 h-3" aria-hidden="true" />
              <span>Reset</span>
            </button>
          )}
        </div>

        {/* Cascade strip: summarizes active error flows and lets the user isolate
            and focus any distinct failing origin when multiple chains overlap. */}
        {cascade && cascade.failing.size > 0 && activeFlow && (
          <div
            role="status"
            aria-live="polite"
            className="pointer-events-auto flex max-w-full flex-wrap items-center gap-x-2.5 gap-y-1.5 rounded-md border border-rose-500/30 bg-slate-950/95 px-3 py-1.5 text-[11px] font-mono text-rose-200"
          >
            <AlertTriangle className="w-3.5 h-3.5 text-rose-400 shrink-0" />
            <span
              className="truncate"
              title={`Error flow: ${activeFlow.path.join(' → ')} (downstream cause last)`}
            >
              {activeFlow.path.join(' → ')}
            </span>
            <span className="text-rose-200/80 shrink-0 tabular-nums">
              {cascade.failing.size} failing
            </span>
            {cascade.flows.length > 1 ? (
              <div className="flex flex-wrap items-center gap-1 ml-auto">
                <button
                  type="button"
                  onClick={() => {
                    setIsolatedFlowOrigin(null);
                    setSelectedNodeId(null);
                  }}
                  className={`rounded-sm border px-2 py-0.5 text-[10px] transition-colors ${
                    isolatedFlowOrigin === null
                      ? 'border-rose-400/60 bg-rose-500/20 text-rose-100 font-semibold'
                      : 'border-slate-700 bg-slate-900 text-slate-300 hover:text-white'
                  }`}
                  title="Show all error flows"
                >
                  All ({cascade.flows.length})
                </button>
                {cascade.flows.map((flow, idx) => {
                  const isActive = isolatedFlowOrigin === flow.origin;
                  return (
                    <button
                      key={flow.origin}
                      type="button"
                      onClick={() => {
                        if (isActive) {
                          setIsolatedFlowOrigin(null);
                          setSelectedNodeId(null);
                        } else {
                          setIsolatedFlowOrigin(flow.origin);
                          setSelectedNodeId(flow.origin);
                        }
                      }}
                      aria-pressed={isActive}
                      className={`rounded-sm border px-2 py-0.5 text-[10px] transition-colors ${
                        isActive
                          ? 'border-rose-400 bg-rose-500/25 text-white font-semibold'
                          : 'border-rose-500/30 bg-rose-500/10 text-rose-200 hover:bg-rose-500/20'
                      }`}
                      title={`Isolate and inspect ${flow.path.join(' → ')} (${formatErrorRate(flow.severity)})`}
                    >
                      {idx + 1}. {flow.origin} · {formatErrorRate(flow.severity)}
                    </button>
                  );
                })}
              </div>
            ) : (
              <button
                type="button"
                onClick={() => {
                  setIsolatedFlowOrigin(activeFlow.origin);
                  setSelectedNodeId(activeFlow.origin);
                }}
                className="btn-press ml-auto shrink-0 rounded-sm border border-rose-500/30 px-2 py-0.5 text-rose-300 hover:bg-rose-500/10 hover:text-rose-200"
                title={`Open and isolate ${activeFlow.origin}`}
              >
                Focus cause
              </button>
            )}
          </div>
        )}
      </div>

      {/* React Flow Viewport */}
      <div ref={containerRef} className="flex-1 w-full h-full relative">
        {nodes.length === 0 ? (
          <EmptyState
            title="No Services Discovered"
            description={`No microservices with active traffic found in namespace "${activeNamespace}".`}
            actionText="Refresh"
            onAction={handleRetry}
          />
        ) : (
          <ReactFlow
            nodes={displayedNodes}
            edges={displayedEdges}
            onNodesChange={handleNodesChange}
            onEdgesChange={onEdgesChange}
            onNodeClick={onNodeClick}
            onEdgeClick={(_, edge) => {
              setIsolatedFlowOrigin(null);
              setSelectedNodeId(null);
              setSelectedEdgeId(edge.id);
            }}
            onPaneClick={() => {
              handleCloseDetail();
              setIsolatedFlowOrigin(null);
            }}
            onNodeMouseEnter={(_, node) => setHoveredId(node.id)}
            onNodeMouseLeave={() => setHoveredId(null)}
            nodesDraggable={!layoutLocked}
            nodeTypes={nodeTypes as any}
            fitView
            onInit={(instance) => {
              flowInstanceRef.current = instance;
            }}
            fitViewOptions={{ padding: 0.15, maxZoom: 1 }}
            minZoom={0.35}
            maxZoom={1.8}
            className="bg-slate-950"
          >
            <Background color="var(--color-slate-800)" gap={24} size={1} />
            {orphanCount > 0 && (
              <Panel position="bottom-center" className="text-[10px]! font-mono text-slate-400">
                isolated · no eBPF peer telemetry
              </Panel>
            )}
            <Controls
              showInteractive={false}
              className="bg-slate-900/90! border! border-slate-700! rounded-md! overflow-hidden"
            >
              <ControlButton
                onClick={() => setLayoutLocked((v) => !v)}
                title={layoutLocked ? 'Unlock layout' : 'Lock layout'}
                aria-label={layoutLocked ? 'Unlock layout' : 'Lock layout'}
              >
                {layoutLocked ? <Lock className="w-3.5 h-3.5 text-cyan-400" /> : <Unlock className="w-3.5 h-3.5" />}
              </ControlButton>
            </Controls>
            <MiniMap
              nodeStrokeWidth={3}
              zoomable
              pannable
              className="bg-slate-900/90! border! border-slate-800! rounded-md! overflow-hidden"
              nodeColor={(node: any) => {
                if ((node.data?.errorRate || 0) > errorWarningThreshold) return 'var(--color-rose-500)';
                if (showAnnotations && (node.data?.latencyP95 || 0) > latencyWarningThreshold) return 'var(--color-amber-500)';
                return 'var(--color-cyan-500)';
              }}
              maskColor="color-mix(in oklch, var(--color-slate-950) 75%, transparent)"
            />
          </ReactFlow>
        )}
      </div>

      {/* Side Detail Panel */}
      {selectedNode && (
        <NodeDetailPanel
          serviceName={selectedNode.data?.label || selectedNode.id}
          nodeType={selectedNode.data?.type}
          nodeNamespace={selectedNode.data?.namespace}
          directionRole={selectedNode.data?.directionRole}
          onClose={handleCloseDetail}
          language={selectedNode.data?.language}
          stats={{
            errorRate: selectedNode.data?.errorRate,
            latencyP95: selectedNode.data?.latencyP95,
            rate: selectedNode.data?.rate,
            bytesRate: selectedNode.data?.bytesRate,
          }}
          errorRole={selectedNode.data?.errorRole}
          causeName={selectedNode.data?.errorCause}
          causeNames={selectedNode.data?.errorCauses}
          failingCallers={Array.from(
            new Set(
              edges
                .filter((e: any) => e.target === selectedNode.id && (e._errorRate || 0) > 0)
                .sort((a: any, b: any) => (b._errorRate || 0) - (a._errorRate || 0))
                .slice(0, 5)
                .map((e: any) => e.source)
            )
          )}
          targetIdentifiers={Array.from(
            new Set(
              edges
                .filter((e: any) => e.target === selectedNode.id)
                .flatMap((e: any) => [
                  ...(e._rpcServices || []),
                  ...(e._serverAddresses || []),
                ])
            )
          )}
          onSelectService={(id) => {
            setSelectedEdgeId(null);
            setSelectedNodeId(id);
          }}
          onFocusCause={selectedNode.data?.onFocusCause}
        />
      )}

      {selectedEdge && (
        <EdgeDetailPanel
          edge={selectedEdge}
          onClose={() => setSelectedEdgeId(null)}
          onSelectService={(id) => {
            setSelectedEdgeId(null);
            setSelectedNodeId(id);
          }}
        />
      )}
    </div>
  );
};
