import type { Incident, Topology } from '../types/api';
import { analyzeTopologyCascade } from './topologyCascade';

export interface IncidentCluster {
  id: string;
  originService: string;
  path: string[];
  affectedServices: string[];
  blastRadius: number;
  severity: 'critical' | 'warning';
  rootIncidents: Incident[];
  symptomIncidents: Incident[];
  allIncidents: Incident[];
  unresolvedCount: number;
  activeCount: number;
  latestSeenMs: number;
  isPropagated: boolean;
}

function findTerminalOrigin(
  startService: string,
  causeMap: Map<string, string>,
): { origin: string; path: string[] } {
  const path = [startService];
  const visited = new Set<string>(path);
  let cursor = startService;
  for (;;) {
    const next = causeMap.get(cursor);
    if (!next || visited.has(next)) break;
    path.push(next);
    visited.add(next);
    cursor = next;
  }
  return { origin: cursor, path };
}

/**
 * Groups raw detector alerts into topology-aware root-cause problem clusters.
 * Falls back cleanly to per-service consolidation if topology is unavailable or
 * has no failing edges linking the alerting services.
 */
export function groupIncidentsByRootCause(
  incidents: Incident[],
  topology: Topology | null,
): IncidentCluster[] {
  if (incidents.length === 0) return [];

  const cascade = topology
    ? analyzeTopologyCascade(topology.nodes ?? [], topology.edges ?? [])
    : null;

  // Build synthetic cause links when topology is absent or missed an edge
  // already observed via callerService evidence.
  const mergedCauseMap = new Map<string, string>(cascade?.cause ?? []);
  const activeServices = new Set(incidents.map((i) => i.service));
  for (const inc of incidents) {
    const caller = inc.evidence?.callerService;
    if (caller && caller !== inc.service && activeServices.has(caller) && !mergedCauseMap.has(caller)) {
      mergedCauseMap.set(caller, inc.service);
    }
  }

  const byOrigin = new Map<
    string,
    {
      origin: string;
      incidents: Incident[];
      bestPath: string[];
    }
  >();

  for (const inc of incidents) {
    const { origin, path } = findTerminalOrigin(inc.service, mergedCauseMap);
    const existing = byOrigin.get(origin);
    if (!existing) {
      byOrigin.set(origin, {
        origin,
        incidents: [inc],
        bestPath: path,
      });
    } else {
      existing.incidents.push(inc);
      if (path.length > existing.bestPath.length) {
        existing.bestPath = path;
      }
    }
  }

  const clusters: IncidentCluster[] = [];
  for (const group of byOrigin.values()) {
    const rootIncidents: Incident[] = [];
    const symptomIncidents: Incident[] = [];
    const serviceSet = new Set<string>();
    let hasCritical = false;
    let unresolvedCount = 0;
    let activeCount = 0;
    let latestSeenMs = 0;

    for (const inc of group.incidents) {
      serviceSet.add(inc.service);
      if (inc.severity === 'critical') hasCritical = true;
      if (inc.status !== 'resolved') unresolvedCount++;
      if (inc.status === 'active') activeCount++;
      const seenMs = Date.parse(inc.lastSeenAt);
      if (Number.isFinite(seenMs) && seenMs > latestSeenMs) latestSeenMs = seenMs;

      if (inc.service === group.origin) {
        rootIncidents.push(inc);
      } else {
        symptomIncidents.push(inc);
      }
    }

    // Sort root/symptom lists by severity then newest first
    const byPriority = (a: Incident, b: Incident) => {
      if (a.status !== 'resolved' && b.status === 'resolved') return -1;
      if (a.status === 'resolved' && b.status !== 'resolved') return 1;
      if (a.severity !== b.severity) return a.severity === 'critical' ? -1 : 1;
      return Date.parse(b.lastSeenAt) - Date.parse(a.lastSeenAt);
    };
    rootIncidents.sort(byPriority);
    symptomIncidents.sort(byPriority);

    clusters.push({
      id: group.origin,
      originService: group.origin,
      path: group.bestPath,
      affectedServices: Array.from(serviceSet).sort(),
      blastRadius: serviceSet.size,
      severity: hasCritical ? 'critical' : 'warning',
      rootIncidents,
      symptomIncidents,
      allIncidents: [...rootIncidents, ...symptomIncidents],
      unresolvedCount,
      activeCount,
      latestSeenMs,
      isPropagated: group.bestPath.length > 1 || symptomIncidents.length > 0,
    });
  }

  clusters.sort((a, b) => {
    const aUnresolved = a.unresolvedCount > 0 ? 1 : 0;
    const bUnresolved = b.unresolvedCount > 0 ? 1 : 0;
    if (aUnresolved !== bUnresolved) return bUnresolved - aUnresolved;
    if (a.severity !== b.severity) return a.severity === 'critical' ? -1 : 1;
    if (a.blastRadius !== b.blastRadius) return b.blastRadius - a.blastRadius;
    return b.latestSeenMs - a.latestSeenMs || a.originService.localeCompare(b.originService);
  });

  return clusters;
}
