# KubeVision AI — Technical Specification & Source of Truth

> **Status Legend:** Every major capability, module, endpoint, and schema in this document is tagged:
> - **`[BUILT]`** — Implemented and verified in the current repository.
> - **`[PARTIAL]`** — Exists in code with incomplete wiring, missing dimensions, or inert UI controls.
> - **`[PLANNED]`** — Specified in `PRD.md`, `docs/architecture.md`, and `../kubevision-extra/`, but **not yet implemented in code**.
>
> **Authority Rule:** Where `PRD.md`, `docs/architecture.md`, or `../kubevision-extra/` (note: the parent folder on disk is `../kubevision-extra/`, not `../kubevision extra/`) conflicts with the codebase, **the codebase is the source of truth** for current behavior, and discrepancies are logged in Section 5.

---

## 1. Stack & Architecture

### 1.1 Implemented Stack (`[BUILT]`)

| Layer | Technology / Libraries | Version / Notes |
|---|---|---|
| Cluster / Runtime | Single-node `k3s` (dev harness) | Pinned optionally via `scripts/setup.sh` (`v1.37.2+k3s1`) |
| eBPF Telemetry | OpenTelemetry eBPF Instrumentation (`otel/ebpf-instrument:v1.0.0`) | Node DaemonSet (`deploy/k8s/collection/obi-*.yaml`) |
| Metrics Store | Prometheus + `kube-state-metrics` + Node Exporter (`kube-prometheus-stack`) | `deploy/helm/prometheus-values.yaml` (7d / 8GiB, `emptyDir`) |
| Log Collection & Store | Fluent Bit DaemonSet → Grafana Loki (`SingleBinary`, TSDB v13) | `deploy/helm/fluent-bit-values.yaml`, `deploy/helm/loki-values.yaml` (168h retention, PVC) |
| Trace Store | Grafana Tempo `3.1.1` (monolithic `target: all`) | `deploy/k8s/collection/tempo-*.yaml` (72h retention, `emptyDir`) |
| Hub / Backend | Go `1.27.4`, Gin `v1.12.0`, `gin-contrib/gzip v1.2.8`, BadgerDB `v4.9.2`, `k8s.io/client-go v0.33.3` | Single binary (`backend/go.mod`) serving API + static SPA |
| Dashboard / Frontend | React `19.2.8`, TypeScript `~6.0.2` (`strict: true`), Vite `8.3.0`, Tailwind CSS `4.3.3`, `@xyflow/react ^12.12.0`, `@dagrejs/dagre ^3.1.1`, `lucide-react ^1.49.0`, `@fontsource/ibm-plex-{sans,mono}` | Code-split SPA (`frontend/package.json`) |

### 1.2 Planned Stack Additions (`[PLANNED]`)

From `PRD.md`, `docs/architecture.md`, and `../kubevision-extra/`:
- **Python Detection & Forecasting:** `scikit-learn` (Isolation Forest), `PyTorch` (LSTM Autoencoder), `Prophet` (continuous pull-based forecaster), plus deterministic statistical signature checks.
- **Queue & Autoscaling:** Redis (TTL deduplication keys + Redis Streams `XADD`) and KEDA `ScaledObject` (`0 -> N` worker scaling).
- **Python RCA Agents:** LangGraph hybrid supervisor orchestrating 4 evidence subagents + reflection/self-validation gates with multi-provider per-role LLMs (`OpenAI`, `Gemini`, `Groq`, `Ollama`).
- **Optional Hybrid Tracing (`../kubevision-extra/research/otel-auto-instrumentation.md`):** OpenTelemetry OTLP ingest + optional OpenTelemetry Operator (`cert-manager` + `otel-collector-contrib`) managed generically per cluster/workload via KubeVision UI & K8s label gating (zero per-app config overrides).

### 1.3 Codebase & Planned Module Map

#### Current Repository (`[BUILT]` unless marked `[PARTIAL]`/`[PLANNED]`)

| Path | Status | Responsibility |
|---|---|---|
| `backend/cmd/server/main.go` | `[BUILT]` | Env parsing, `development`/`production` mode & token guard, BadgerDB init + 5m GC goroutine, K8s Warning Event informer, SPA static hosting + `/api/*` JSON 404 fallback, HTTP server & 10s graceful shutdown. |
| `backend/models/config.go` | `[BUILT]` | Defaults (`DefaultNamespace="boutique"`, `DefaultCluster="k3s"`, `DefaultWindow="5m"`), `UISettings`, `ThresholdSettings`, `DisplaySettings`, `Baseline`, `HealthResponse`. |
| `backend/models/observability.go` | `[BUILT]` | Provenance constants (`SourceMetrics`, `SourceClientObserved`, `SourceTraces`, `SourceEstimated`) and wire structs (`Topology`, `Node`, `Edge`, `Service`, `Endpoint`, `Trace`, `Span`, `TraceLogs`, `LogEntry`, `LogVolumeBucket`, `KubernetesEvent`, `ClusterInfo`, `PodInfo`, `PVCInfo`, `Incident`, `IncidentEvidence`). |
| `backend/internal/storage/badger.go` | `[BUILT]` | Embedded BadgerDB wrapper (`NewStore`, `Close`, `Set`, `SetWithTTL`, `Get`, `Delete`, `List`, `IterateValues`, `RunValueLogGC`, `DefaultRetentionTTL = 7d`). |
| `backend/internal/clients/k8s/client.go` | `[BUILT]` | `client-go` client: 12s singleflight-cached `GetPods`, `GetClusterInfo`, `GetNamespaces` + `FilterUserNamespaces`, `WatchWarningEvents`/`WatchAllWarningEvents` (Add+Update), `GetServiceClusterIPs`, `GetPodIPs`, `GetDeclaredServiceEndpoints`, `GetServicePortProtocols`, `GetPersistentVolumeClaims`, protocol/workload extractors. |
| `backend/internal/clients/prometheus/client.go` | `[BUILT]` | PromQL HTTP client (`30s` timeout), `FetchParallel`, `MetricServiceName`, `ResolveRPCTarget`/`BuildServiceLookup` (corrects mislabeled OBI `server_address` via `rpc_method`), RED/edge/endpoint/DB/network-flow/`target_info`/cAdvisor/KSM/node-exporter queries, `ParseMetricEntries`, `FiniteMetricValue`. |
| `backend/internal/clients/loki/client.go` | `[BUILT]` | Loki HTTP client (`30s` timeout), `QueryRange`, `BuildLogQL`, `BuildLogQLForServices`, `GetLogVolume`, `Health`, `normalizeLogLine` (unwraps Fluent Bit JSON envelopes). |
| `backend/internal/clients/tempo/client.go` | `[BUILT]` | Tempo HTTP client (`30s` timeout), `SearchTraces` (TraceQL + tag fallback, oversampling, `2ms` health-probe filter + fallback), `GetTrace` (status guard, 45s/256-entry cache, `reparentOrphanSpans`, `enrichGenericRPCNames`, `noteLanguage`), `WarmServiceLanguages`. |
| `backend/internal/services/topology.go`, `topology_nodes.go`, `topology_flows.go`, `topology_metrics.go` | `[BUILT]` | Builds `Topology` from K8s pods + 12 parallel Prometheus queries; corrects client RPC targets via `rpc_method`, synthesizes `external`/`cross-namespace`/scaled-to-zero nodes, emits deterministic hashed `Edge.ID`s, computes rate/error/latency with `weakerSource` provenance and 10s histogram-peg guard. |
| `backend/internal/services/baseliner.go` | `[BUILT]` | Namespace-scoped `rate`, `error_rate`, `latency_{p50,p95,p99}` baselines per service (`/`) and per HTTP/gRPC endpoint (`ep:<endpoint>`) with 7d TTL, `finiteMetric` guard, and non-nil sorted slice reads. |
| `backend/internal/services/detector.go` | `[BUILT]` | Statistical anomaly & SLO breach detector (30s ticker + on-demand scan): evaluates RED breaches (`error_rate`, `latency_p95`, relative `latency_regression` against baselines), `pod_crash`, `oom_killed`, `probe_unhealthy`, `cpu_saturation`, `memory_saturation`, `pvc_pending`, and K8s Warning events; tracks caller-side evidence and auto-resolves stale incidents. |
| `backend/internal/api/routes.go`, `validation.go`, `handlers*.go`, `languages.go` | `[BUILT]` | Gin `/api/v1` router, CORS, gzip, `mutationAuth`, **20 route handlers** (15 GET + 5 mutation), bounded 5s `ttlResponseCache` (`128` entries) on `/topology` and `/services`, 5m baseline auto-recalc (`5m/15m/1h`), 30s statistical detector ticker, language merge (`target_info` > Tempo). |
| `frontend/src/App.tsx`, `main.tsx`, `index.css` | `[BUILT]` | Workbench shell, lazy-loaded 8-tab view switcher gated by `configReady`, Tailwind 4 OKLCH tokens (`frontend/design.md`). |
| `frontend/src/context/AppContext.tsx`, `useApp.ts` | `[BUILT]` | Global state: active tab, hash routing (`#/<tab>`, `#/trace/<id>`), namespace, time window, refresh interval/count, health, config, toasts, `selectedService`, `selectedTraceId`, `logSeed`, `traceSeed`, `navResetCount`. |
| `frontend/src/services/api.ts` | `[BUILT]` | Single HTTP facade for all 20 `/api/v1/*` routes; `fetchMutation` reads `sessionStorage` token and prompts on `401`. |
| `frontend/src/types/api.ts` | `[BUILT]` | TypeScript contracts mirroring all `[BUILT]` Go wire structs (`HealthResponse`, `Topology`, `Service`, `Endpoint`, `Trace`, `Span`, `TraceLogs`, `LogEntry`, `KubernetesEvent`, `ClusterInfo`, `UISettings`, `Baseline`, `LogVolumeBucket`, `Incident`, `IncidentEvidence`, `IncidentScanResponse`). |
| `frontend/src/components/topology/{DependencyGraph,ServiceNode,NodeDetailPanel}.tsx`, `lib/topologyCascade.ts` | `[BUILT]` | React Flow + dagre LR/TB dependency graph with `Lock layout` toggle, compact/hover edge labels, `Inbound`/`Outbound`/`Egress` role labeling, multi-chain cascade attribution & flow isolation strip, search neighborhood focus, endpoint drawer, `Caller: <caller>` & expanded error/timeout log pivots. |
| `frontend/src/components/services/{ServicesView,EndpointList,BaselinesModal}.tsx` | `[BUILT]` | Service RED table (`ErrorRateSource` aware), inline endpoint quantiles, BadgerDB per-endpoint & service baselines modal + recalculate trigger. |
| `frontend/src/components/traces/{TracesView,TraceWaterfall,TraceFlameGraph,SpanDetail,TraceLogsPanel}.tsx`, `lib/{trace,cascade,serviceColor}.ts` | `[BUILT]` | Trace search (`serviceName`, `status`, `minDuration`), waterfall (clock-skew clamp, cycle-safe subtree collapse, `Baselines: On/Off` P95 markers & `N.Nx p95` badges, `>=500ms` empty-gap compression, zoom minimap), flame graph, cascade origin/culprit attribution, multi-service trace logs modal, inferred badges. |
| `frontend/src/components/logs/{LogsView,FilterCombobox,LogEntryRow}.tsx` | `[BUILT]` | Loki log viewer, interactive log-volume/error-spike histogram (click bar to zoom slice), unified Pod/Service combobox, Keyword preset/recent combobox, interleaved vs by-pod grouping, raw/JSON unwrap, event/trace-window & keyword-fallback handling. |
| `frontend/src/components/events/EventsView.tsx` | `[BUILT]` | Persisted Warning Events table filtered client-side by `timeWindow`, with quick `1h`/`24h` window wideners and per-event `Logs` drilldown (`±2m` around observed timestamps). |
| `frontend/src/components/cluster/{ClusterView,PodDetailModal}.tsx` | `[BUILT]` | Cluster summary (pods, restarts, CPU/Mem, PVCs), Pod table with CPU/Mem usage/limits, PVC sub-tab, Pod detail modal (`formatAge`, pod-scoped `Logs` drilldown). |
| `frontend/src/components/incidents/IncidentsView.tsx` | `[BUILT]` | Live Statistical Incident Center fed by `/api/v1/incidents` (`Active`/`Acknowledged`/`Resolved` filters, `Scan Now`, `Acknowledge`, `Resolve`, evidence metrics/baselines, and deep pivots to `Logs`, `Caller logs`, `K8s Events`, `Tracing`, and `Baselines`); ML anomalies & LLM RCA reports remain `[PLANNED]`. |
| `frontend/src/components/settings/SettingsView.tsx` | `[BUILT]` | Persists 8 thresholds (RED + CPU/Mem, with `warning < critical` validation) and 3 display toggles via `PUT /config`; wired into Topology, Services, Endpoints, Cluster, Logs, and SpanDetail (`theme` field remains dark-only). |
| `deploy/k8s/collection/*`, `deploy/helm/*`, `scripts/*` | `[BUILT]` | Collection manifests (OBI + Tempo), Helm values (Prometheus, Loki, Fluent Bit), and single-node `k3s` dev scripts (`setup.sh`, `all.sh`, `dev-up.sh`, `demo-app.sh`). |

#### Planned Modules & Services (`[PLANNED]` — from `../kubevision-extra/` & `docs/architecture.md`)

| Planned Component | Source Reference | Intended Responsibility |
|---|---|---|
| `backend/internal/gateway` (Go Hub module) | `PRD.md:51`, `docs/architecture.md:206-211`, `../kubevision-extra/kubevision_ai_system_architecture_data_flow_diagram.html` | 5-step ingest pipeline: schema/pointer validation → Redis 300s TTL dedupe → rate-limit → blast-radius/severity prioritization → BadgerDB persist & Redis Stream `XADD`; plus WebSocket/SSE push, fed by `detector.go` + Python ML/Prophet services. |
| ML Anomaly Detection Service (Python) | `PRD.md:41-44`, `docs/architecture.md:178-186`, `../kubevision-extra/diagrams_mermaid.md:361-370` | Stage 1 Isolation Forest screening (`>0.75`, fast-track `>0.92`) → Stage 2 LSTM Autoencoder reconstruction-error z-score verification → emits `AnomalyEvent` with evidence pointers. |
| Prophet Forecaster Service (Python) | `PRD.md:45`, `docs/architecture.md:188-193` | Continuous pull loop over Prometheus `query_range` (hourly `fit()`, 5–15m `predict()`), pushes capacity forecasts to Go Hub (`forecast:*`). |
| LangGraph RCA Orchestrator & 4 Subagents (Python) | `PRD.md:53-57`, `docs/architecture.md:227-241`, `../kubevision-extra/diagrams_mermaid.md:383-404` | Redis Stream consumer (KEDA-scaled `0 -> N`) → parallel Network/Metrics/Log/K8s-Event agents → Reflection Gate (`>=3/4` evidence types) → RCA Generator → Self-Validation Gate → Hub API (`report:rca:*`). |
| Backend Container & Helm Chart (`deploy/`) | `README.md:43-52`, `scripts/README.md:134-136` | `Dockerfile`, Go Hub Deployment/Service/Secret/RBAC, Python worker Deployments + KEDA `ScaledObject`, Redis, and persistent PVCs for Prometheus/Tempo. |
| MCP Server Endpoint (`backend/internal/mcp` / `/mcp`) | `SPEC.md §4` | Read-only Model Context Protocol server exposing topology, incidents, baselines, aggregate trace summaries/outliers, and PromQL/Loki evidence queries to external SRE/coding agents. |

---

## 2. Implemented Flows & Contracts (`[BUILT]`)

### 2.1 Working End-to-End Flows

1. **Zero-Touch Telemetry Ingestion (`[BUILT]`):**
   - `obi` DaemonSet (`deploy/k8s/collection/obi-daemonset.yaml`) instruments all non-system namespaces (`k8s_namespace: "*"` excluding `kube-system`, `monitoring`, `kube-public`, `kube-node-lease` in `deploy/k8s/collection/obi-configmap.yaml`), exports RED & `obi_network_flow_bytes_total` + `target_info` metrics on `:8999` (scraped every `15s` via `obi-servicemonitor.yaml`), and exports OTLP/HTTP traces with `OTEL_EBPF_BPF_CONTEXT_PROPAGATION=all` to `tempo.monitoring.svc.cluster.local:4318/v1/traces`.
   - Fluent Bit tails container logs and ships them to `loki.monitoring.svc.cluster.local:3100` with labels `job=fluentbit`, `kubernetes_namespace_name`, `kubernetes_pod_name`, `kubernetes_container_name`.
   - On backend startup (`backend/cmd/server/main.go:148-164`), a scoped `corev1.Event` informer watches all user namespaces (`WatchAllWarningEvents` when `OBSERVED_NAMESPACES` is unset/`*`) or configured namespaces (`WatchWarningEvents`) and upserts `Type=="Warning"` events on **both** `AddFunc` and `UpdateFunc` into BadgerDB under `event:k8s:<namespace>:<uid>` with a 7-day TTL (`storage.DefaultRetentionTTL`).
2. **Dependency Graph & Service RED Aggregation (`[BUILT]`):**
   - `GET /api/v1/topology` checks a 5s bounded `ttlResponseCache`, calls `TopologyService.GetTopology` (`backend/internal/services/topology.go`) which fetches cached pods (`12s` TTL + singleflight), K8s service protocols, ClusterIPs, and PodIPs, then runs **12 concurrent PromQL queries** via `prometheus.FetchParallel` (`topology_metrics.go:391-406`): HTTP/gRPC/DB client rates & latencies, network flows (inbound + outbound), edge errors, and server HTTP/gRPC latencies.
   - Unknown targets become `cross-namespace` (`<ns>/<svc>`) or `external` (`external:<name>`) nodes (`topology_nodes.go:29-49`). Unmeasured edge rates fall back to peer rates labeled `estimated` (`topology_metrics.go:318-326`). `Edge.ID`s are deterministic sorted SHA-256 hashes of `(source, target)`. Node `LatencyP95` prefers server latency unless pegged `>= 10.0s` while caller-observed latency is `< 5.0s` (`topology.go:133`).
   - `GET /api/v1/services` checks the 5s `ttlResponseCache`, triggers a throttled (2m) async `tempoClient.WarmServiceLanguages` backfill, fetches pods + **7 concurrent PromQL queries** (`handlers_services.go:100-112`), borrows missing rates from topology edges (`enrichMissingServiceRatesFromTopology`), and merges runtime languages (`target_info` > Tempo `telemetry.sdk.language` vote in `handlers_services.go` / `languages.go`).
3. **Trace Search, Inference Repair & Waterfall/Flamegraph/Log Correlation (`[BUILT]`):**
   - `GET /api/v1/traces` builds a TraceQL query (`serviceName`, `status`, `minDuration`, `start`/`end`) with legacy tag search fallback (`tempo/client.go:271-289`), oversamples `max(limit*8, 1000)`, filters health probes (`2ms` default pass, falling back to unbounded if empty), sorts candidates newest-first, and fetches span details across `8` workers using a 45s / 256-entry deep-cloned cache (`tempo/client.go:40-60,315-423,649-707`).
   - `tempo.Client.GetTrace` checks HTTP status codes, normalizes OTLP JSON spans, derives error status from OTLP status + HTTP/gRPC/error attributes, runs `reparentOrphanSpans` (attaching orphan client spans to same-service hosting spans by time-window adjacency and setting `ParentInferred: true`), runs `enrichGenericRPCNames` (copying `rpc.method` from paired opposite-kind spans when generic `grpc`/`*`/`_OTHER`, setting `RPCNameInferred: true` + `kubevision.rpc_method_inferred="true"`), and votes on `telemetry.sdk.language`. `TraceWaterfall.tsx` overlays historical P95 baselines (`Baselines: On/Off`, dashed tick + `N.Nx p95` badges) and collapses `>=500ms` empty thread/context-reuse gaps (`computeTimelineLayout`).
   - `GET /api/v1/traces/:trace_id/logs` resolves all trace participant services, pads `[minStart - 2s, maxEnd + 3s]`, queries Loki (`limit=300`), maps pods to `WorkloadName`, and returns chronological `TraceLogs`.
4. **Logs, Baselines, Cluster & Config (`[BUILT]`):**
   - `GET /api/v1/logs` & `GET /api/v1/logs/volume` query Loki (`BuildLogQL` + `normalizeLogLine` JSON unwrap; `count_over_time` total & error buckets).
   - `StartBaselineAutoRecalc` (`routes.go:47`, `handlers.go:56-80`) calculates `rate`, `error_rate`, and `latency_{p50,p95,p99}` every `5m` for `["5m", "15m", "1h"]` across active namespaces (at service `/` and per HTTP/gRPC endpoint `ep:<endpoint>` levels) and writes namespace-scoped keys (`baseline:<ns>:<svc>:...`) with a 7d TTL.
   - `GET /api/v1/cluster` returns K8s version, node readiness, namespace pods + PVCs, pod CPU/Mem usage & limits (4 parallel Prom queries), and cluster CPU/Mem totals (4 Prom queries).
   - `App.tsx` waits for `configReady` (`GET /api/v1/config`) before mounting data views, then syncs `activeTab`/`selectedTraceId` with `window.location.hash` and drives view refreshes via `refreshCount`.
5. **Statistical Incident Detection & Lifecycle (`[BUILT]`):**
   - `StartDetector` (`routes.go:48`, `handlers.go:85-112`) scans every `30s` (`ScanNamespace` also triggerable via `POST /api/v1/incidents/scan`) across RED signals, baselines (`latency_regression`), K8s pods (`pod_crash`, `oom_killed`, `probe_unhealthy`), cAdvisor/KSM saturation (`cpu_saturation`, `memory_saturation`, `pvc_pending`), and Warning events (`k8s_warning`), recording `CallerService` evidence on client-observed errors and auto-resolving cleared active incidents while preserving `acknowledged` status until recovery.

### 2.2 BadgerDB Schema (`[BUILT]`)

Owned solely by `backend/internal/storage/badger.go` (`NumVersionsToKeep(1)`, 5m `RunValueLogGC`):

| Key Pattern | Value Type | TTL | Writer / Reader |
|---|---|---|---|
| `config:ui_settings` | `models.UISettings` JSON | None | `PUT /config` / `GET /config` (`handlers_config.go`) |
| `baseline:<ns>:<service>:<metric>:<window>` | `models.Baseline` JSON | 7d (`DefaultRetentionTTL`) | `Baseliner.CalculateBaselines` / `GetBaselines` (`baseliner.go`), `Detector` (`detector.go`) |
| `baseline:<ns>:<service>:ep:<endpoint>:<metric>:<window>` | `models.Baseline` JSON | 7d (`DefaultRetentionTTL`) | `Baseliner.CalculateBaselines` / `GetBaselines` (`baseliner.go`) |
| `event:k8s:<namespace>:<uid>` | `models.KubernetesEvent` JSON | 7d (`DefaultRetentionTTL`) | K8s Warning informer (`main.go:150`) / `GET /events` & `Detector` (`handlers_cluster.go`, `detector.go`) |
| `incident:stat:<ns>:<service>:<rule>` | `models.Incident` JSON | 7d (`DefaultRetentionTTL`) | `Detector.ScanNamespace` / `ListIncidents` / `UpdateIncidentStatus` (`detector.go`, `handlers_incidents.go`) |

### 2.3 HTTP API Contract (`[BUILT]`)

Base path: `/api/v1` (`backend/internal/api/routes.go:50-73` — **20 route handlers**: 15 GET + 5 mutation). Middleware stack: `gin.Logger` → `gin.Recovery` → `corsMiddleware` → `gzip.DefaultCompression` → `mutationAuth`. Error envelope across all handlers: `{"error": "<message>"}`.

| Method & Path | Auth | Params / Body | Response Shape | Notes |
|---|---|---|---|---|
| `GET /api/v1/health` | None | — | `models.HealthResponse` (`status`, `prometheus`, `loki`, `tempo`, `k8s`) | Always HTTP `200` (`status: "ok"`); 5s ctx for Prom/Loki/Tempo + 15s K8s `GetClusterInfo`. |
| `GET /api/v1/topology` | None | `?namespace&window` | `models.Topology` (`{nodes, edges}`) | 5s `ttlResponseCache`. Returns empty `{nodes:[], edges:[]}` if `k8sClient == nil`. |
| `GET /api/v1/services` | None | `?namespace&window` | `models.Service[]` | 5s `ttlResponseCache`. Returns `[]` if `k8sClient == nil`. |
| `GET /api/v1/services/:name/endpoints` | None | `:name` (`validServiceName`), `?namespace&window` | `models.Endpoint[]` | Uncached; up to 15 sequential Prom queries; falls back to K8s Service ports if empty. |
| `GET /api/v1/services/:name/baselines` | None | `:name` (`validServiceName`), `?namespace&window` | `models.Baseline[]` (empty slice `[]` if none) | Scans Badger `baseline:<ns>:<name>:`; filters by `window` if provided. |
| `POST /api/v1/baselines/recalculate` | Bearer (if `API_TOKEN` set) | `?namespace&window` | `{"status":"ok","message":"baselines recalculated"}` | Synchronous Prom queries + BadgerDB writes for service & per-endpoint `rate`, `error_rate`, `latency_{p50,p95,p99}`. |
| `GET /api/v1/traces` | None | `?serviceName\|service`, `limit` (`1..100`, def `20`), `window` (`1m..24h`), `status` (`error\|ok\|unset`), `minDuration\|minDurationMs` | `models.Trace[]` | Cluster-wide (no `namespace` param); filters out `>12` parentless spans & health probes. |
| `GET /api/v1/traces/:trace_id` | None | `:trace_id` (`^[a-fA-F0-9]{32}$`) | `models.Trace` | Repaired & enriched spans; 45s cache in `tempo.Client`. |
| `GET /api/v1/traces/:trace_id/logs` | None | `:trace_id` (32 hex), `?namespace` | `models.TraceLogs` | Queries Loki across all trace services in `[minStart-2s, maxEnd+3s]` (`limit=300`). |
| `GET /api/v1/logs` | None | `?namespace&pod&filter&limit&start&end` (`limit` `1..500` def `100`; `filter` regex `<=256`; `start`/`end` Unix ns def last 1h) | `models.LogEntry[]` | `pod` validated as DNS-1123 subdomain; `filter` compiled as regex (`(?i)` prefixed). |
| `GET /api/v1/logs/volume` | None | `?namespace&pod&service&window&start&end&step` (`start`/`end` Unix **seconds**, def last `15m`) | `models.LogVolumeBucket[]` | Returns `[]` if `lokiClient == nil`; auto-steps `15s`/`30s`/`1m`/`5m`. |
| `GET /api/v1/config` | None | — | `models.UISettings` | Falls back to `defaultSettings` on Badger miss; sanitizes `namespace` & `timeWindow`. |
| `PUT /api/v1/config` | Bearer (if `API_TOKEN` set) | Body: `models.UISettings` JSON | `models.UISettings` | Validates `namespace` (`validNamespace` + allowlist when static) and `timeWindow` via `validWindow`. |
| `GET /api/v1/cluster` | None | `?namespace` | `models.ClusterInfo` | Returns `Name:"unknown", Status:"k8s not connected"` if `k8sClient == nil`. |
| `GET /api/v1/namespaces` | None | — | `string[]` | Queries `k8sClient.GetNamespaces` + `FilterUserNamespaces` when `DynamicNamespaces` (`OBSERVED_NAMESPACES` unset/`*`), else returns configured list. |
| `GET /api/v1/events` | None | `?namespace&limit` (`1..500`, def `100`) | `models.KubernetesEvent[]` | Scans Badger `event:k8s:<ns>:`, sorts newest `lastObservedAt` first, truncates to `limit`. |
| `GET /api/v1/incidents` | None | `?namespace\|all`, `?status`, `?severity`, `?limit` (`1..500`, def `100`) | `models.Incident[]` | Lists persisted statistical incidents (`active`/`acknowledged`/`resolved`, `warning`/`critical`) sorted active-first, newest-first. |
| `POST /api/v1/incidents/scan` | Bearer (if `API_TOKEN` set) | `?namespace&window` | `models.IncidentScanResponse` (`{status, incidents}`) | Runs synchronous `Detector.ScanNamespace` using persisted thresholds and updates BadgerDB incident state. |
| `POST /api/v1/incidents/:id/acknowledge` | Bearer (if `API_TOKEN` set) | `:id` (`<ns>:<svc>:<rule>`) | `models.Incident` | Marks incident `acknowledged`; preserves acknowledgment across scans until resolved. |
| `POST /api/v1/incidents/:id/resolve` | Bearer (if `API_TOKEN` set) | `:id` (`<ns>:<svc>:<rule>`) | `models.Incident` | Marks incident `resolved` with `resolvedAt` timestamp. |

### 2.4 Environment Variables & Defaults (`[BUILT]`)

| Variable | Default (`main.go` / `vite.config.ts`) | Notes |
|---|---|---|
| `PORT` | `8090` | Go HTTP listen port (`scripts/all.sh` & `dev-up.sh` also assume `8090`). |
| `KUBEVISION_MODE` | Auto (`production` if `KUBERNETES_SERVICE_HOST` set, else `development`) | Must be `development` or `production`. |
| `LISTEN_HOST` | `127.0.0.1` (dev) / `0.0.0.0` (prod) | Override bind address. |
| `API_TOKEN` | `""` (dev) | Required `>= 32` chars with no leading/trailing whitespace in `production`; protects non-GET/HEAD/OPTIONS routes. |
| `CORS_ALLOWED_ORIGINS` | `""` | Comma-separated exact origins; if empty, allows `http(s)://localhost[:port]` & `127.0.0.1[:port]`. |
| `PROMETHEUS_URL` | `http://prometheus-kube-prometheus-prometheus.monitoring.svc:9090` | Local dev scripts port-forward `:9090`. |
| `LOKI_URL` | `http://loki-gateway.monitoring.svc` | Local dev scripts port-forward `:3100` to `svc/loki-gateway:80`. |
| `TEMPO_URL` | `http://tempo.monitoring.svc:3200` | Local dev scripts port-forward `:3200`. |
| `DB_PATH` | `./data/kubevision` | BadgerDB directory (`0755`). |
| `OBSERVED_NAMESPACE` | `boutique` | Must be included in `OBSERVED_NAMESPACES` if both are set. |
| `OBSERVED_NAMESPACES` | Empty / `*` (dynamic cluster-wide user namespaces) | Comma-separated DNS-1123 allowlist, or unset/`*` for cluster-wide user namespace discovery via K8s API. |
| `CLUSTER_NAME` | `k3s` | Display name in `ClusterInfo` and `HealthResponse.k8s`. |
| `FRONTEND_DIR` | `../frontend/dist` | Static SPA mount if directory exists. |
| `VITE_API_TARGET` | `http://localhost:8090` | Vite dev `/api` proxy (`frontend/vite.config.ts`). |

---

## 3. Invariants (DO NOT BREAK)

1. **Zero-Required-App-Changes & OBI Propagation Rules:**
   - Observed workloads must never require code changes or sidecars (`PRD.md:7`, `docs/architecture.md:7`).
   - Do **not** set `OTEL_EBPF_PROMETHEUS_EXTRA_RESOURCE_ATTRIBUTES` in `deploy/k8s/collection/obi-daemonset.yaml` (documented startup panic on OBI 0.15.2+ at lines 107–116).
   - While OBI is the sole span producer, `OTEL_EBPF_BPF_CONTEXT_PROPAGATION=all` and `OTEL_EBPF_KUBE_METADATA_ENABLE=true` are required (`obi-daemonset.yaml:133-139`). When OTel SDK instrumentation is active on any workload (user-supplied or UI-toggled), OBI must gate it generically via pod label (`kubevision.io/tracing=sdk` → `exports: ["metrics"]`) and SDKs must set `OTEL_METRICS_EXPORTER=none` so OBI keeps owning RED metrics without duplicate spans or `exclude_otel_instrumented_services` metric suppression.
2. **Evidence Provenance & Absent ≠ Zero:**
   - Every rate/latency (and endpoint error rate) carries a provenance tag (`metrics`, `client-observed`, `traces`, `estimated`); unmeasured values stay `0`/`undefined` with empty source (`models/observability.go:7-21`, `handlers_test.go`).
   - Topology node aggregation (`topology.go:101-106`, `topology_metrics.go:57-68`) must continue using `weakerSource()` so borrowed/estimated edges never masquerade as direct Prometheus measurements.
   - Heuristic trace repairs (`ParentInferred`, `RPCNameInferred` + `kubevision.rpc_method_inferred`) must stay explicitly flagged and rendered distinctly in `TraceWaterfall.tsx`, `TraceFlameGraph.tsx`, and `SpanDetail.tsx`.
3. **OBI Metric & Datastore Latency Guards:**
   - OBI 0.15+/1.0 does not emit `service_name` as a metric label on RED series; PromQL queries must group by `k8s_owner_name` alongside `service_name` and resolve via `prometheus.MetricServiceName()` (`prometheus/client.go:142-157`).
   - **Never** wire `db_server_operation_duration_seconds_*` for datastore latency: on persistent connections it pairs request N with response N+1 (`~320ms` vs `0.16ms` actual). Datastore latency must come from caller-side `db_client_*` labeled `SourceClientObserved` (`topology_metrics.go:340-358`).
   - Preserve the `>= 10.0s` Prometheus histogram-boundary extrapolation peg guard (`topology.go:133`, `handlers_services.go:126-140`).
4. **Unit Discipline Across API Boundaries:**
   - Prometheus latencies = **seconds** (frontend multiplies `* 1000`); Tempo `Trace.DurationMs` = **ms**; `Span.StartTime`/`Duration` = **nanoseconds**; Loki `/logs` `start`/`end` = **Unix nanoseconds** (`BigInt` in `LogsView.tsx:33`); `/logs/volume` `start`/`end` = **Unix seconds**.
5. **BadgerDB Ownership, TTLs & Informer Upserts:**
   - Go Hub is the single BadgerDB writer; shutdown must follow `srv.Shutdown` → `cancelRun()` → `background.Wait()` → `store.Close()` (`main.go:188-193`) so GC/informers/baseliner never write to a closed DB.
   - `RunValueLogGC` must continue ignoring `badger.ErrNoRewrite` (`storage/badger.go:76-78`).
   - `WatchWarningEvents` must upsert on **both** `AddFunc` and `UpdateFunc` (`k8s/client.go:248-250`) because Kubernetes increments `.Count` on existing Event objects during crash loops.
6. **Frontend Stability & Honesty:**
   - `App.tsx:56` (`if (!configReady)`) must stay intact so data views do not double-fetch before persisted `namespace`/`timeWindow` load.
   - `DependencyGraph.tsx:219-236` must recompute dagre layout only when `structureKey` changes, preserving user-dragged positions during metric refreshes.
   - Background polls (`refreshCount`) must not blank views; `requestSeq` guards prevent stale list overwrites; `IncidentsView.tsx` must never render fabricated data without explicit simulation labeling (`frontend/design.md:76-82`).
7. **API Security & SPA Routing Separation:**
   - `noRouteHandler` (`main.go:196-206`) must keep returning `404 JSON` for `/api` and `/api/*` so typos never return `200 index.html`.
   - Production startup must keep enforcing `len(API_TOKEN) >= 32` (`main.go:89-91`), constant-time bearer comparison (`routes.go:125`), exact-origin CORS (`routes.go:72-106`), and PromQL/LogQL input quoting/validation (`validation.go`, `prometheus.serverAddressPattern`, `loki.BuildLogQL`).

---

## 4. Remaining Scope (`[PARTIAL]` / `[PLANNED]`)

| Feature / Component | Tag | What Remains & How It Hooks Into Existing Code |
|---|---|---|
| **Settings Thresholds & Theme** | `[PARTIAL]` | `SettingsView.tsx` thresholds (RED + CPU/Mem) and `display` (`showProtocolStats`, `showK8sMetadata`, `showAnnotations`) are wired into UI views; only `UISettings.theme` remains inert (`index.html:2` dark-only). |
| **Baseline Auto-Recalc Window Parity** | `[PARTIAL]` | Namespace-scoped service + per-endpoint baselines (`rate`, `error_rate`, `latency_{p50,p95,p99}`), `latency_regression` detection, and `TraceWaterfall.tsx` P95 overlay + `>=500ms` gap compression are `[BUILT]`. Auto-recalc still runs `5m/15m/1h` (`handlers.go:57`) vs 7 UI windows (other windows populate via `POST /baselines/recalculate`). |
| **Read Auth & RBAC** | `[PLANNED]` | `mutationAuth` (`routes.go:117-132`) skips all `GET`s even when production binds `0.0.0.0`. **Decided:** defer read auth and 3-role RBAC (`UserProfile`: Administrator, SRE Lead, Developer in `../kubevision-extra/KubeVision_AI_SRS_3.pdf`) until the core ML/Gateway/RCA product is complete. |
| **2-Stage ML Pipeline (Python)** | `[PLANNED]` | Deterministic statistical signature & SLO breach detection is `[BUILT]` in Go Hub (`detector.go`). Remaining: Python Stage 1 Isolation Forest (`>0.75` screen, `>0.92` fast-track) + Stage 2 LSTM Autoencoder (`z-score` gate) (`PRD.md:41-44`, `docs/architecture.md:178-186`) posting `AnomalyEvent`s to Go Hub Gateway. |
| **Prophet Continuous Forecaster (Python)** | `[PLANNED]` | Implement pull-based Prophet service: hourly `fit()` + 5–15m `predict()` over Prometheus `query_range` (`docs/architecture.md:188-193`). Hook: POST forecast payloads to Go Hub for BadgerDB `forecast:*` storage and Cluster/PVC capacity warnings. |
| **Go Hub Gateway (`internal/gateway`), Redis & KEDA** | `[PLANNED]` | Create `backend/internal/gateway` implementing 5-step pipeline (validate → Redis 300s TTL dedupe → rate-limit → prioritize using `TopologyService` blast radius → persist `event:anomaly:*` in BadgerDB & `XADD` to Redis Stream), add Redis client to `backend/go.mod`, add ingest endpoints + WebSocket/SSE stream in `backend/internal/api/routes.go` (wire contract deferred to Phase 2), and add Redis + KEDA `ScaledObject` manifests under `deploy/`. |
| **LangGraph Multi-Agent RCA Runtime (Python)** | `[PLANNED]` | Consume Redis Stream events; hybrid supervisor fans out to 4 subagents (Network → Tempo, Metrics → Prometheus, Log → Loki, K8s Event → Prometheus KSM + Go Hub `/api/v1/events`), enforces `>=3/4` Reflection Gate, generates Markdown `RCAReport` with self-validation (`docs/architecture.md:227-241`). Hook: POST report to Go Hub (`report:rca:*` in BadgerDB); read hot-reloadable per-role `config:llm:*` (`LLMConfig`). |
| **ML/RCA Incident Integration, Expanded Settings & Config Audit Trail** | `[PLANNED]` | Statistical Incidents UI (`IncidentsView.tsx`) is `[BUILT]`. Remaining: add `AnomalyEvent`, `RCAReport`, and `LLMConfig` types/panels + `GET /api/v1/anomalies`, `GET /api/v1/rca-reports`, annotate/re-run routes; add `config:{detection,llm,forecaster,gateway,retention}:*` tabs & `AuditRecord` versioning/rollback (`docs/architecture.md:258-295`). |
| **In-Cluster Deployment & CI** | `[PLANNED]` | Add backend `Dockerfile`, Python service Dockerfiles, app Helm chart / K8s Deployment+Service+Secret+RBAC (granting `events`, `pods`, `services`, `nodes`, `persistentvolumeclaims` read), optional PVCs for Prometheus/Tempo (`emptyDir` today), and CI workflow (`go test ./...`, `tsc -b`, `oxlint`, `vite build`). |
| **Hybrid OTel SDK + eBPF Tracing (Generic & UI-Driven)** | `[PLANNED]` | **Decided:** Keep cluster config 100% app-agnostic (zero hardcoded app/demo overrides). eBPF (OBI) remains the universal zero-touch baseline (`k8s_namespace: "*"` excluding system namespaces) for RED metrics, flows, and fallback spans, complemented by passive OTLP ingest (`:4317/:4318`) for any SDK-instrumented service. **Rules & UI workflow:** (1) `obi-configmap.yaml` uses one generic selector rule (`k8s_pod_labels: {kubevision.io/tracing: "sdk"}` → `exports: ["metrics"]`) so OBI keeps emitting RED metrics while dropping duplicate spans for SDK-owned pods; (2) SDKs set `OTEL_METRICS_EXPORTER=none`; (3) Services / `NodeDetailPanel` surface **Telemetry Source (`OTel SDK` vs `eBPF`)** per service and offer a **Deep Tracing (OTel SDK)** control — if the OTel Operator is installed, patching the selected workload's `instrumentation.opentelemetry.io/inject-<detected-lang>` annotation, `kubevision.io/tracing: "sdk"` label, `OTEL_SERVICE_NAME`, and namespace `Instrumentation` CR (`OTEL_METRICS_EXPORTER=none`), or providing a copyable OTLP snippet otherwise; (4) `tempo/client.go` normalizes language-specific SDK span names (Node `grpc.*`, Python leading `/`) and tags every span with `telemetrySource` (`otel-sdk` vs `ebpf`) alongside `ParentInferred`/`RPCNameInferred` in `TraceWaterfall.tsx`. |
| **Aggregate Trace Analysis (Heatmap, Error Grouping & Slow-Tail Diff)** | `[PLANNED]` | Upgrade `TracesView.tsx` from single-trace inspection to aggregate troubleshooting: time-bucketed latency & error heatmaps, automated grouping of top error reasons per endpoint across failing traces, and slow-tail vs. baseline trace attribute/span diffing (leveraging stored per-endpoint baselines in `baseliner.go`). |
| **Per-Service Threshold Overrides** | `[PLANNED]` | Allow per-service overrides of global RED and resource-saturation thresholds (`warning` / `critical`) from `SettingsView.tsx` and `NodeDetailPanel.tsx`, persisted in BadgerDB (`config:detection:overrides:<ns>:<svc>`) and evaluated by `detector.go` + UI status indicators. |
| **Agent-Ready MCP Endpoint (`/mcp`)** | `[PLANNED]` | Expose KubeVision's topology, active/resolved incidents, per-endpoint baselines, trace error summaries/outliers, single traces, and PromQL/Loki/K8s evidence queries as read-only Model Context Protocol (MCP) tools so external agents can triage clusters directly without screen-scraping. |

---

## 5. Doc vs. Code Conflicts & Tech Debt

### 5.1 Documentation vs. Code Conflicts

1. **Roadmap Written in Present Tense (`PRD.md`, `README.md`, `docs/architecture.md`):**
   - `README.md:3-4` ("→ ML anomaly detection → Go hub") and `README.md:43-52` (in-cluster Helm deployment) describe unbuilt components alongside shipped ones.
   - `PRD.md:22-82` and `docs/architecture.md:5,169-242` describe Python ML, Prophet, `internal/gateway`, Redis/KEDA, LangGraph agents, and hot-reloadable `config:*` namespaces in present tense; none exist in the codebase (`docs/architecture.md:219,247,249,250` and `IncidentsView.tsx:4-8` acknowledge they are planned).
2. **Alerting Gap (`deploy/helm/prometheus-values.yaml:5`):**
   - `alertmanager.enabled: false` carries the comment `# KubeVision handles alerting (gateway module)`, but no gateway or alerting engine exists.
3. **Collector Naming & Hybrid Tracing Contradictions:**
   - `PRD.md:29,72` and `../kubevision-extra/diagrams_mermaid.md:206,217,254,286` still reference "Grafana Beyla" and `BEYLA_*` / `SDK spans`, whereas `deploy/k8s/collection/obi-daemonset.yaml:68` runs `otel/ebpf-instrument:v1.0.0` (OBI) with `OTEL_EBPF_*` and zero SDKs.
   - `docs/architecture.md:9` states hybrid OTel SDK tracing is planned while `docs/architecture.md:101,303,318` states KubeVision never carries an SDK.
4. **RBAC Documentation Incomplete (`README.md:48`, `scripts/README.md:130-132`):**
   - Docs state the backend ServiceAccount needs `get/list/watch` on core `events`, omitting that `backend/internal/clients/k8s/client.go` also reads `nodes`, `pods`, `services`, `persistentvolumeclaims`, and `/version`.
5. **Config UI & Badger Key Space Overstatement (`docs/architecture.md:258-295`):**
   - Docs list 6 `config:*` prefixes (`detection`, `llm`, `retention`, `forecaster`, `gateway`, `ui`) and versioned `AuditRecord` rollback; code only implements `config:ui_settings` (`handlers_config.go:11,38`).
6. **Gitignored Design Docs (`.gitignore:34`):**
   - `docs/` (containing `docs/architecture.md`) is gitignored while tracked files (`deploy/helm/prometheus-values.yaml:14`) cite `docs/architecture.md`.

### 5.2 Existing Tech Debt & Fragile Areas (Verified in Current Code)

- **Backend Security, Caching & Fan-Out:**
  - All 15 `GET` routes are unauthenticated even when `KUBEVISION_MODE=production` binds `0.0.0.0` (`routes.go:53-72`, `main.go:111`).
  - `responseCache` (`handlers.go:125-173`) is a bounded `ttlResponseCache` (`128` entries, TTL-evicted), though it still lacks `singleflight` deduplication across concurrent cache misses.
  - `GET /health` always returns HTTP `200` (`handlers.go:235-283`) even when dependencies fail, and Loki/Tempo/K8s error branches still surface raw error strings (`Prometheus` returns `"error"`).
  - `tempo.SearchTraces` oversamples `max(limit*8, 1000)` candidates (`tempo/client.go:58-59`); `GetServiceEndpoints` executes up to 15 sequential Prometheus queries (`handlers_endpoints.go:57-158`).
  - `GET /events` (`handlers_cluster.go:175-217`) loads all Badger values under `event:k8s:<ns>:`, unmarshals all, sorts with `time.Parse`, then truncates.
  - Raw upstream errors (including internal Prometheus/Loki/Tempo URLs) are returned in HTTP `500` JSON responses (`handlers_traces.go`, `handlers_cluster.go`).
  - `HTTP` server (`main.go:187-193`) has `15s` `WriteTimeout` while downstream HTTP clients (`prometheus`, `loki`, `tempo`) use `30s` timeouts; no `ReadHeaderTimeout` or `MaxHeaderBytes`.
- **Backend Correctness & Dead Code:**
  - `handlers_services.go:122-135` assigns/adds `svc.ErrorRate` per series rather than rate-weighted aggregation.
  - Retained helper currently unused on `HEAD`: `storage.Store.Delete` (`storage/badger.go` — kept for Gateway/Config cleanup).
- **Frontend Bugs & Debt:**
  - **Inert Theme:** `UISettings.theme` is persisted, but the dashboard is dark-only (`index.html:2`, `index.css:53`).
  - **Stale Errors on Background Refresh:** `DependencyGraph.tsx` & `ServicesView.tsx` suppress refresh errors once data is non-empty; `TracesView.tsx` fires an uncached `getServices` call just for `<datalist>`.
  - **No `AbortController`:** `frontend/src/services/api.ts` passes no `AbortSignal` on any request; `LogsView.tsx` renders up to 500 unvirtualized rows keyed by index and re-parses JSON per render.
  - **Custom Namespace Input:** `Header.tsx` allows entering arbitrary namespace text that triggers `400`s across views if not in `OBSERVED_NAMESPACES`.
- **Ops & Repo Debt:**
  - `scripts/setup.sh:122` tests `[ -f /sys/firmware/efi/efivars ]` (a directory, so the Secure Boot check never executes).
  - `scripts/dev-up.sh:198` hardcodes `VITE_API_TARGET=http://localhost:8090` regardless of `PORT`.
  - `deploy/k8s/collection/obi-configmap.yaml` uses OBI Config v1 (`discovery:` / `routes:`), which is frozen in OBI `v1.0.0` (no new features/bug fixes), and `obi-daemonset.yaml` does not override `OTEL_EBPF_BPF_MAX_TRANSACTION_TIME` (default `5m` in OBI `v1.0.0` `pkg/obi/config.go`).
  - Prometheus & Tempo use `emptyDir` (`stack pause` wipes metrics/trace history). No `Dockerfile`, no app manifests, no CI workflow, and no `LICENSE`.

---

## 6. Architectural Decisions & Open Items

### Locked Decisions
1. **Tracing Model:** Generic Hybrid — eBPF (OBI) everywhere by default for RED metrics, flows, and fallback traces, paired with passive OTel OTLP ingest + generic label gating (`kubevision.io/tracing: "sdk"` → `exports: ["metrics"]`) and `OTEL_METRICS_EXPORTER=none` on SDKs, managed generically from the UI without hardcoded per-app overrides.
2. **Trace-ID Pollution:** Keep all spans intact; visually collapse `>= 500ms` empty thread/goroutine-bound context-reuse gaps in `TraceWaterfall.tsx`, optionally tighten `OTEL_EBPF_BPF_MAX_TRANSACTION_TIME` (from OBI `v1.0.0`'s `5m` default) for OBI-only workloads, and upgrade non-Go services cleanly via UI-managed or user-provided OTel SDK traces.
3. **Multi-Namespace Scope:** Configure OBI to auto-exclude system namespaces (`kube-system`, `monitoring`, `kube-public`, `kube-node-lease`), and namespace-scope BadgerDB baselines (`baseline:<ns>:<svc>:<metric>:<window>`).
4. **Statistical Detector:** Implement deterministic failure signature & SLO breach detection inside the **Go Hub** (`backend/internal/services/detector.go`).
5. **Auth & RBAC:** Deferred until core ML/Gateway/RCA features are complete; keep `API_TOKEN` on mutations in production.
6. **Docs Hygiene:** Keep `docs/` gitignored until cleaned up; `SPEC.md` is the tracked engineering source of truth.

### Open (Deferred to Implementation Phase)
- **Internal Hub Ingestion Contract:** Exact `/api/v1/internal/*` routes, payloads, and Redis Stream key/group names to be finalized when building `backend/internal/gateway` and Python services.
