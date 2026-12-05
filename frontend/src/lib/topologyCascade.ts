import type { Edge, Node } from '../types/api';

export type TopologyErrorRole = 'origin' | 'inherited';

export interface TopologyErrorFlow {
  /** Upstream → … → origin service IDs (length 1 for standalone origins). */
  path: string[];
  /** Leaf service ID that originated this error chain. */
  origin: string;
  /** Highest measured error rate along this origin (node or incoming cause edge). */
  severity: number;
}

export interface TopologyCascade {
  /** Service id → measured error rate; only services that actually report errors. */
  failing: Map<string, number>;
  roles: Map<string, TopologyErrorRole>;
  /** Inherited service id → primary downstream service whose failures explain it. */
  cause: Map<string, string>;
  /** Inherited service id → all failing downstream services (highest error rate first). */
  causes: Map<string, string[]>;
  /** Upstream → … → origin service chains, real cascades only (length ≥ 2). */
  chains: string[][];
  /** Every distinct failure flow (including standalone origins), worst severity first. */
  flows: TopologyErrorFlow[];
}

/**
 * Attribute failures on the topology the same way the trace view does.
 *
 * Direction matters: an edge points caller → callee, so a failing service whose
 * *outgoing* call also fails inherited the failure from downstream. The service
 * at the end of that chain (no failing callee) is the origin. Only error rates
 * measured on the graph are used — traffic shape alone is not evidence.
 */
export function analyzeTopologyCascade(nodes: Node[], edges: Edge[]): TopologyCascade {
  const failing = new Map<string, number>();
  for (const node of nodes) {
    const rate = node.errorRate;
    if (typeof rate === 'number' && Number.isFinite(rate) && rate > 0) {
      failing.set(node.id, rate);
    }
  }

  const failingEdges = edges.filter(
    (edge) => typeof edge.errorRate === 'number' && edge.errorRate > 0
  );
  const roles = new Map<string, TopologyErrorRole>();
  const cause = new Map<string, string>();
  const causes = new Map<string, string[]>();

  for (const id of failing.keys()) {
    const downstreamEdges = failingEdges
      .filter((edge) => edge.source === id && edge.target !== id && failing.has(edge.target))
      .sort((a, b) => (b.errorRate ?? 0) - (a.errorRate ?? 0));
    if (downstreamEdges.length > 0) {
      roles.set(id, 'inherited');
      const targets = Array.from(new Set(downstreamEdges.map((edge) => edge.target)));
      cause.set(id, targets[0]);
      causes.set(id, targets);
    } else {
      roles.set(id, 'origin');
    }
  }

  const flows: TopologyErrorFlow[] = [];
  for (const [id, role] of roles) {
    if (role !== 'origin') continue;
    const path = [id];
    const seen = new Set<string>(path);
    let cursor = id;
    const maxIncomingErr = failingEdges
      .filter((edge) => edge.target === id && edge.source !== id)
      .reduce((max, edge) => Math.max(max, edge.errorRate ?? 0), 0);
    for (;;) {
      const upstream = failingEdges
        .filter(
          (edge) =>
            edge.target === cursor && roles.get(edge.source) === 'inherited' && !seen.has(edge.source)
        )
        .sort((a, b) => (b.errorRate ?? 0) - (a.errorRate ?? 0))[0];
      if (!upstream) break;
      path.unshift(upstream.source);
      seen.add(upstream.source);
      cursor = upstream.source;
    }
    flows.push({
      path,
      origin: id,
      severity: Math.max(failing.get(id) ?? 0, maxIncomingErr),
    });
  }

  flows.sort((a, b) => b.severity - a.severity || b.path.length - a.path.length || a.origin.localeCompare(b.origin));
  const chains = flows
    .filter((flow) => flow.path.length > 1)
    .map((flow) => flow.path)
    .sort((a, b) => b.length - a.length);

  return { failing, roles, cause, causes, chains, flows };
}
