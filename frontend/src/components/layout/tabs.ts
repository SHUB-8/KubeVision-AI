import React from 'react';
import {
  Waypoints,
  Server,
  GitBranch,
  Terminal,
  Activity,
  Boxes,
  Zap,
  SlidersHorizontal,
} from 'lucide-react';
import type { TabType } from '../../context/useApp';

export interface TabItem {
  id: TabType;
  label: string;
  description: string;
  icon: React.ComponentType<{ className?: string }>;
}

export const TABS: TabItem[] = [
  { id: 'topology', label: 'Topology', description: 'Live service dependency graph from eBPF peer flows', icon: Waypoints },
  { id: 'services', label: 'Services', description: 'RED metrics per service, with endpoint drill-down', icon: Server },
  { id: 'traces', label: 'Traces', description: 'Distributed trace search and span waterfall', icon: GitBranch },
  { id: 'logs', label: 'Logs', description: 'Pod log stream from Loki', icon: Terminal },
  { id: 'events', label: 'K8s Events', description: 'Persisted Kubernetes Warning Events', icon: Activity },
  { id: 'cluster', label: 'Cluster', description: 'Nodes, pods and cluster health', icon: Boxes },
  { id: 'incidents', label: 'Incidents', description: 'Deterministic statistical detections and incident triage', icon: Zap },
  { id: 'settings', label: 'Settings', description: 'Alert thresholds and display options', icon: SlidersHorizontal },
];
