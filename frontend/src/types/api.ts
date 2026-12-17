export interface HealthResponse {
  status: string;
  prometheus: string;
  loki: string;
  tempo: string;
  k8s: string;
}

/**
 * Where a number came from. A p95 computed from a handful of sampled spans and
 * a histogram_quantile over every request on the wire are not the same evidence
 * and must not look identical on screen.
 *   metrics   - measured by eBPF/OBI, read from Prometheus (full request stream)
 *   traces    - derived by the backend from sampled Tempo spans
 *   estimated - borrowed from a peer's measured rate, not observed on this edge
 * Absent (undefined) means "no data" and must render as such, never as 0.
 */
export type MetricSource = 'metrics' | 'client-observed' | 'traces' | 'estimated';

export interface Node {
  id: string;
  label: string;
  type: string;
  namespace: string;
  protocol?: string;
  /** Runtime language reported by telemetry (OBI target_info and trace
      resource attributes): "go" | "java" | "nodejs" | "python" | "cpp" | ...
      Empty when no instrumented process reported one — never inferred from an
      image name. */
  language?: string;
  rate?: number;
  errorRate?: number;
  latencyP95?: number;
  bytesRate?: number;
  rateSource?: MetricSource;
  latencySource?: MetricSource;
  labels?: Record<string, string>;
}

export interface Edge {
  id: string;
  source: string;
  target: string;
  protocol?: string;
  rate?: number;
  errorRate?: number;
  latencyP95?: number;
  bytesRate?: number;
  rateSource?: MetricSource;
  latencySource?: MetricSource;
  rpcServices?: string[];
  serverAddresses?: string[];
}

export interface Topology {
  nodes: Node[];
  edges: Edge[];
}

export interface Service {
  name: string;
  namespace: string;
  status: string;
  replicas: number;
  ready: number;
  labels?: Record<string, string>;
  /** Runtime language reported by the service's trace resource attributes:
      "go" | "java" | "nodejs" | "python" | "cpp" | "ruby" | ... */
  language?: string;
  rate: number;
  errorRate: number;
  latencyP95: number;
  rateSource?: MetricSource;
  errorRateSource?: MetricSource;
  latencySource?: MetricSource;
}

export interface Endpoint {
  service: string;
  path: string;
  method?: string;
  latencyP50: number;
  latencyP95: number;
  latencyP99: number;
  rate: number;
  errorRate: number;
  rateSource?: MetricSource;
  errorRateSource?: MetricSource;
  latencySource?: MetricSource;
}

export interface Span {
  traceId: string;
  spanId: string;
  parentSpanId?: string;
  kind?: string;
  /**
   * True when the original parent span was never exported (OBI's per-
   * connection context limitation on multiplexed HTTP/2/gRPC) and the backend
   * re-attached this span to its caller's hosting span by time-window
   * adjacency. The link is an inference and must render differently from an
   * observed parent link.
   */
  parentInferred?: boolean;
  /**
   * True when the operation name was recovered from the opposite end of the
   * same call (same trace, matching RPC target + time window) instead of being
   * captured on this span's connection. OBI's generic tracer cannot decode the
   * HPACK-compressed path of connections it did not observe from their first
   * byte, so non-Go spans can lose the method. The value is an inference and
   * must render differently from an observed name.
   */
  rpcNameInferred?: boolean;
  operationName: string;
  serviceName: string;
  startTime: number;
  duration: number; // in nanoseconds or microseconds
  statusCode: string;
  /** OTLP status.message — the recorded failure reason, when the tracer had one. */
  statusMessage?: string;
  podName?: string;
  nodeName?: string;
  attributes?: Record<string, string>;
}

export interface Trace {
  traceId: string;
  rootServiceName?: string;
  rootTraceName?: string;
  rootInferred?: boolean;
  durationMs?: number;
  spanCount?: number;
  spans: Span[];
}

export interface LogEntry {
  timestamp: string;
  stream: string;
  labels?: Record<string, string>;
  line: string;
}

export interface TraceLogEntry extends LogEntry {
  /** Service that emitted the line, when the pod could be mapped to a workload. */
  service?: string;
}

/** Logs emitted by every service participating in one trace, around its window. */
export interface TraceLogs {
  traceId: string;
  services: string[];
  startNs: number;
  endNs: number;
  truncated?: boolean;
  limit?: number;
  entries: TraceLogEntry[];
}

export interface KubernetesEvent {
  uid: string;
  namespace: string;
  name: string;
  type: string;
  reason: string;
  message: string;
  count: number;
  firstObservedAt: string;
  lastObservedAt: string;
  involvedObjectKind: string;
  involvedObjectName: string;
  involvedObjectUid: string;
  reportingComponent?: string;
}

export interface PodInfo {
  name: string;
  namespace: string;
  status: string;
  ready: boolean;
  node: string;
  ip: string;
  restarts: number;
  age: string;
  workloadName?: string;
  images?: string[];
  waitingReason?: string;
  terminatedReason?: string;
  cpuUsageCores?: number;
  cpuLimitCores?: number;
  memoryUsageBytes?: number;
  memoryLimitBytes?: number;
}

export interface PVCInfo {
  name: string;
  namespace: string;
  status: string;
  volumeName?: string;
  capacity?: string;
  storageClass?: string;
  accessModes?: string[];
  age?: string;
}

export interface ClusterInfo {
  name: string;
  version: string;
  node: string;
  status: string;
  pods?: PodInfo[];
  pvcs?: PVCInfo[];
  cpuUsageCores?: number;
  cpuTotalCores?: number;
  memoryUsageBytes?: number;
  memoryTotalBytes?: number;
}

export interface LogVolumeBucket {
  timestamp: number;
  total: number;
  errors: number;
}

export interface ThresholdSettings {
  errorRateWarning: number;
  errorRateCritical: number;
  latencyWarning: number;
  latencyCritical: number;
  cpuWarning: number;
  cpuCritical: number;
  memoryWarning: number;
  memoryCritical: number;
}

export interface DisplaySettings {
  showAnnotations: boolean;
  showProtocolStats: boolean;
  showK8sMetadata: boolean;
}

export interface UISettings {
  theme: string;
  refreshInterval: number;
  timeWindow: string;
  namespace: string;
  thresholds: ThresholdSettings;
  display: DisplaySettings;
}

export interface Baseline {
  namespace?: string;
  service: string;
  endpoint: string;
  metric: string;
  value: number;
  window: string;
  updatedAt: string;
}

export interface IncidentEvidence {
  pod?: string;
  callerService?: string;
  metric?: string;
  source?: string;
  eventReason?: string;
  logKeyword?: string;
  traceStatus?: 'error' | 'ok' | 'unset';
  minDurationMs?: number;
  promql?: string;
  baselineValue?: number;
}

export interface Incident {
  id: string;
  namespace: string;
  service: string;
  rule: string;
  category: 'red' | 'pod' | 'resource' | 'storage' | string;
  detector: string;
  severity: 'warning' | 'critical';
  status: 'active' | 'acknowledged' | 'resolved';
  title: string;
  summary: string;
  value?: number;
  threshold?: number;
  unit?: string;
  occurrences: number;
  firstSeenAt: string;
  lastSeenAt: string;
  acknowledgedAt?: string;
  resolvedAt?: string;
  evidence?: IncidentEvidence;
}

export interface ServiceMetricsPoint {
  timestamp: number;
  rate: number;
  errorRate: number;
  latencyP50: number;
  latencyP95: number;
  latencyP99: number;
}

export interface LatencyHeatmapSeries {
  buckets: string[];
  timestamps: number[];
  counts: number[][];
}

export interface DeploymentRollout {
  revision: string;
  timestamp: string;
  deployment: string;
  oldImages?: string[];
  newImages?: string[];
  summary?: string;
}

export interface ServiceTimeSeries {
  service: string;
  namespace: string;
  window: string;
  startSec: number;
  endSec: number;
  stepSec: number;
  points: ServiceMetricsPoint[];
  heatmap?: LatencyHeatmapSeries;
  markers: DeploymentRollout[];
  markersAvailable: boolean;
  metricsError?: string;
}
