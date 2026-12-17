package models

// Provenance values for RateSource / LatencySource. Every number the UI shows
// must be able to say where it came from: a p95 computed from a handful of
// sampled spans and a histogram_quantile over every request on the wire are
// not the same evidence, and must not look identical on screen.
const (
	// SourceMetrics - measured by eBPF/OBI, scraped from Prometheus.
	SourceMetrics = "metrics"
	// SourceClientObserved - measured on the CALLER side of an interaction and
	// attributed to the target (e.g. a datastore's latency taken from the
	// db_client_* histogram of its callers, because the server-side histogram
	// is unreliable on persistent connections). Real measurements, but of the
	// other endpoint's view of the interaction.
	SourceClientObserved = "client-observed"
	// SourceTraces - derived by this backend from Tempo spans (sampled).
	SourceTraces = "traces"
	// SourceEstimated - borrowed from a peer's measured rate because this
	// service's own L7 protocol is not parsed (e.g. Redis RESP).
	SourceEstimated = "estimated"
)

type Node struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Type      string `json:"type"`
	Namespace string `json:"namespace"`
	Protocol  string `json:"protocol,omitempty"`
	// Language is the runtime OBI or the service's own SDK reported via the
	// telemetry.sdk.language attribute ("go", "java", "nodejs", ...). Observed
	// telemetry only: never inferred from an image name or a port number, and
	// empty for external / cross-namespace nodes that have no local process.
	Language   string  `json:"language,omitempty"`
	Rate          float64           `json:"rate,omitempty"`
	ErrorRate     float64           `json:"errorRate,omitempty"`
	LatencyP95    float64           `json:"latencyP95,omitempty"`
	BytesRate     float64           `json:"bytesRate,omitempty"`
	RateSource    string            `json:"rateSource,omitempty"`
	LatencySource string            `json:"latencySource,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
}

type Edge struct {
	ID              string   `json:"id"`
	Source          string   `json:"source"`
	Target          string   `json:"target"`
	Protocol        string   `json:"protocol,omitempty"`
	Rate            float64  `json:"rate,omitempty"`
	ErrorRate       float64  `json:"errorRate,omitempty"`
	LatencyP95      float64  `json:"latencyP95,omitempty"`
	BytesRate       float64  `json:"bytesRate,omitempty"`
	RateSource      string   `json:"rateSource,omitempty"`
	LatencySource   string   `json:"latencySource,omitempty"`
	RPCServices     []string `json:"rpcServices,omitempty"`
	ServerAddresses []string `json:"serverAddresses,omitempty"`
}

type Topology struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
}

type Service struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace"`
	Status    string            `json:"status"`
	Replicas  int32             `json:"replicas"`
	Ready     int32             `json:"ready"`
	Labels    map[string]string `json:"labels,omitempty"`
	// Language is the runtime the service's spans report via the
	// telemetry.sdk.language resource attribute ("go", "java", "nodejs", ...).
	// Empty when the service has not produced any trace yet.
	Language string `json:"language,omitempty"`
	// RED metrics sourced from OBI via Prometheus or borrowed from a topology
	// edge. Zero when there was no measurement in the requested window.
	Rate            float64 `json:"rate"`
	ErrorRate       float64 `json:"errorRate"`
	LatencyP95      float64 `json:"latencyP95"`
	RateSource      string  `json:"rateSource,omitempty"`
	ErrorRateSource string  `json:"errorRateSource,omitempty"`
	LatencySource   string  `json:"latencySource,omitempty"`
}

type Endpoint struct {
	Service    string  `json:"service"`
	Path       string  `json:"path"`
	Method     string  `json:"method,omitempty"`
	LatencyP50 float64 `json:"latencyP50"`
	LatencyP95 float64 `json:"latencyP95"`
	LatencyP99 float64 `json:"latencyP99"`
	Rate       float64 `json:"rate"`
	ErrorRate  float64 `json:"errorRate"`
	// Sources identify the evidence behind each value. They are empty when the
	// corresponding value was not measured.
	RateSource      string `json:"rateSource,omitempty"`
	ErrorRateSource string `json:"errorRateSource,omitempty"`
	LatencySource   string `json:"latencySource,omitempty"`
}

type Span struct {
	TraceID      string `json:"traceId"`
	SpanID       string `json:"spanId"`
	ParentSpanID string `json:"parentSpanId,omitempty"`
	// Kind is the normalized OTLP span kind ("client", "server", "internal",
	// "producer", "consumer"); empty when the exporter did not set one.
	Kind string `json:"kind,omitempty"`
	// ParentInferred is set when the original parent span was never exported
	// (the known OBI limitation on long-lived multiplexed HTTP/2/gRPC
	// connections) and this backend re-attached the span to the serving span
	// of its target service using time + target adjacency. The UI must render
	// such links differently from observed ones.
	ParentInferred bool `json:"parentInferred,omitempty"`
	// RPCNameInferred is set when the operation name was recovered from the
	// opposite end of the same call (same trace, same RPC target) instead of
	// being captured on this span's connection. OBI's generic tracer cannot
	// decode the HPACK-compressed :path of connections it did not observe from
	// their first byte, so non-Go spans may export rpc.method="_OTHER" with the
	// generic name "grpc"; when the paired span has the method (Go uprobes, or
	// instrumentation on the other side), the backend copies it. The value is
	// an inference and the UI must label it as such.
	RPCNameInferred bool              `json:"rpcNameInferred,omitempty"`
	OperationName   string            `json:"operationName"`
	ServiceName     string            `json:"serviceName"`
	StartTime       int64             `json:"startTime"`
	Duration        int64             `json:"duration"`
	StatusCode      string            `json:"statusCode"`
	// StatusMessage is the span's recorded failure reason (OTLP status.message).
	// For an RPC error this is often the only place the cause is written down:
	// a failing callee may log it to stderr while the caller logs nothing.
	StatusMessage   string            `json:"statusMessage,omitempty"`
	PodName         string            `json:"podName,omitempty"`
	Namespace       string            `json:"namespace,omitempty"`
	NodeName        string            `json:"nodeName,omitempty"`
	Attributes      map[string]string `json:"attributes,omitempty"`
}

type Trace struct {
	TraceID         string `json:"traceId"`
	RootServiceName string `json:"rootServiceName,omitempty"`
	RootTraceName   string `json:"rootTraceName,omitempty"`
	RootInferred    bool   `json:"rootInferred,omitempty"`
	DurationMs      int64  `json:"durationMs,omitempty"`
	SpanCount       int    `json:"spanCount,omitempty"`
	Spans           []Span `json:"spans"`
}

// TraceLogEntry is a log line attributed to the service that emitted it.
type TraceLogEntry struct {
	LogEntry
	Service string `json:"service,omitempty"`
}

// TraceLogs are the log lines every service participating in a trace emitted
// around that trace's time window.
type TraceLogs struct {
	TraceID   string          `json:"traceId"`
	Services  []string        `json:"services"`
	StartNS   int64           `json:"startNs"`
	EndNS     int64           `json:"endNs"`
	Truncated bool            `json:"truncated,omitempty"`
	Limit     int             `json:"limit,omitempty"`
	Entries   []TraceLogEntry `json:"entries"`
}

type LogEntry struct {
	Timestamp string            `json:"timestamp"`
	Stream    string            `json:"stream"`
	Labels    map[string]string `json:"labels,omitempty"`
	Line      string            `json:"line"`
}

type KubernetesEvent struct {
	UID                string `json:"uid"`
	Namespace          string `json:"namespace"`
	Name               string `json:"name"`
	Type               string `json:"type"`
	Reason             string `json:"reason"`
	Message            string `json:"message"`
	Count              int32  `json:"count"`
	FirstObservedAt    string `json:"firstObservedAt"`
	LastObservedAt     string `json:"lastObservedAt"`
	InvolvedObjectKind string `json:"involvedObjectKind"`
	InvolvedObjectName string `json:"involvedObjectName"`
	InvolvedObjectUID  string `json:"involvedObjectUid"`
	ReportingComponent string `json:"reportingComponent,omitempty"`
}

type PodInfo struct {
	Name             string   `json:"name"`
	Namespace        string   `json:"namespace"`
	Status           string   `json:"status"`
	Ready            bool     `json:"ready"`
	Node             string   `json:"node"`
	IP               string   `json:"ip"`
	Restart          int32    `json:"restarts"`
	Age              string   `json:"age"`
	WorkloadName     string   `json:"workloadName,omitempty"`
	WaitingReason    string   `json:"waitingReason,omitempty"`
	TerminatedReason string   `json:"terminatedReason,omitempty"`
	Images           []string `json:"images,omitempty"`
	CPUUsageCores    float64  `json:"cpuUsageCores,omitempty"`
	CPULimitCores    float64  `json:"cpuLimitCores,omitempty"`
	MemoryUsageBytes float64  `json:"memoryUsageBytes,omitempty"`
	MemoryLimitBytes float64  `json:"memoryLimitBytes,omitempty"`
}

type ServiceMetricsPoint struct {
	Timestamp  int64   `json:"timestamp"`
	Rate       float64 `json:"rate"`
	ErrorRate  float64 `json:"errorRate"`
	LatencyP50 float64 `json:"latencyP50"`
	LatencyP95 float64 `json:"latencyP95"`
	LatencyP99 float64 `json:"latencyP99"`
}

type LatencyHeatmapSeries struct {
	Buckets    []string    `json:"buckets"`
	Timestamps []int64     `json:"timestamps"`
	Counts     [][]float64 `json:"counts"`
}

type DeploymentRollout struct {
	Revision   string   `json:"revision"`
	Timestamp  string   `json:"timestamp"`
	Deployment string   `json:"deployment"`
	OldImages  []string `json:"oldImages,omitempty"`
	NewImages  []string `json:"newImages,omitempty"`
	Summary    string   `json:"summary,omitempty"`
}

type ServiceTimeSeries struct {
	Service          string                `json:"service"`
	Namespace        string                `json:"namespace"`
	Window           string                `json:"window"`
	StartSec         int64                 `json:"startSec"`
	EndSec           int64                 `json:"endSec"`
	StepSec          int64                 `json:"stepSec"`
	Points           []ServiceMetricsPoint `json:"points"`
	Heatmap          *LatencyHeatmapSeries `json:"heatmap,omitempty"`
	Markers          []DeploymentRollout   `json:"markers"`
	MarkersAvailable bool                  `json:"markersAvailable"`
	MetricsError     string                `json:"metricsError,omitempty"`
}

type PVCInfo struct {
	Name         string   `json:"name"`
	Namespace    string   `json:"namespace"`
	Status       string   `json:"status"` // Bound, Pending, Lost
	VolumeName   string   `json:"volumeName,omitempty"`
	Capacity     string   `json:"capacity,omitempty"`
	StorageClass string   `json:"storageClass,omitempty"`
	AccessModes  []string `json:"accessModes,omitempty"`
	Age          string   `json:"age,omitempty"`
}

type ClusterInfo struct {
	Name             string    `json:"name"`
	Version          string    `json:"version"`
	Node             string    `json:"node"`
	Status           string    `json:"status"`
	Pods             []PodInfo `json:"pods,omitempty"`
	PVCs             []PVCInfo `json:"pvcs,omitempty"`
	CPUUsageCores    float64   `json:"cpuUsageCores,omitempty"`
	CPUTotalCores    float64   `json:"cpuTotalCores,omitempty"`
	MemoryUsageBytes float64   `json:"memoryUsageBytes,omitempty"`
	MemoryTotalBytes float64   `json:"memoryTotalBytes,omitempty"`
}

type LogVolumeBucket struct {
	Timestamp int64 `json:"timestamp"` // Unix seconds
	Total     int64 `json:"total"`
	Errors    int64 `json:"errors"`
}

// IncidentEvidence holds pointers back to the source-of-truth stores (Prometheus,
// Loki, Tempo, K8s Events) so operators can pivot directly from an incident to
// raw evidence without duplicating telemetry payloads in BadgerDB.
type IncidentEvidence struct {
	Pod           string  `json:"pod,omitempty"`
	CallerService string  `json:"callerService,omitempty"`
	Metric        string  `json:"metric,omitempty"`
	Source        string  `json:"source,omitempty"` // metrics, client-observed, k8s-event, k8s-pod
	EventReason   string  `json:"eventReason,omitempty"`
	LogKeyword    string  `json:"logKeyword,omitempty"`
	TraceStatus   string  `json:"traceStatus,omitempty"`
	MinDurationMs int     `json:"minDurationMs,omitempty"`
	PromQL        string  `json:"promql,omitempty"`
	BaselineValue float64 `json:"baselineValue,omitempty"`
}

// Incident is a deduplicated failure signature or threshold breach detected
// by the Go Hub's deterministic statistical detector.
type Incident struct {
	ID             string           `json:"id"`
	Namespace      string           `json:"namespace"`
	Service        string           `json:"service"`
	Rule           string           `json:"rule"`     // error_rate, latency_p95, pod_crash, oom_killed, probe_unhealthy, cpu_saturation, memory_saturation, pvc_pending
	Category       string           `json:"category"` // red, pod, resource, storage
	Detector       string           `json:"detector"` // statistical
	Severity       string           `json:"severity"` // warning, critical
	Status         string           `json:"status"`   // active, acknowledged, resolved
	Title          string           `json:"title"`
	Summary        string           `json:"summary"`
	Value          float64          `json:"value,omitempty"`
	Threshold      float64          `json:"threshold,omitempty"`
	Unit           string           `json:"unit,omitempty"` // ratio, s, cores, count
	Occurrences    int              `json:"occurrences"`
	FirstSeenAt    string           `json:"firstSeenAt"`
	LastSeenAt     string           `json:"lastSeenAt"`
	AcknowledgedAt string           `json:"acknowledgedAt,omitempty"`
	ResolvedAt     string           `json:"resolvedAt,omitempty"`
	Evidence       IncidentEvidence `json:"evidence,omitempty"`
}
