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
| Hub / Backend | Go `1.27.4`, Gin `v1.12.0`, `gin-contrib/gzip v1.2.8`, BadgerDB `v4.9.2`, `k8s.io/client-go v0.33.3` | Single binary (`backend/go.mod`) serving API + static SPA; new cache/HTTP-client layers use the Go standard library only |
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
| `backend/cmd/server/main.go` | `[BUILT]` | Env parsing (`resolveTelemetryEndpoints`: production requires explicit `PROMETHEUS_URL`/`LOKI_URL`/`TEMPO_URL`; development defaults to `localhost:9090/3100/3200`), `development`/`production` mode & token guard, BadgerDB init + 5m GC goroutine, K8s Warning Event informer (`store.UpsertK8sEvent`), SPA static hosting + `/api/*` JSON 404 fallback, HTTP server (`ReadTimeout 15s`, `WriteTimeout 45s`, `IdleTimeout 60s`) & 10s graceful shutdown. |
| `backend/internal/cache/ttl.go` | `[BUILT]` | Generic bounded `TTLSingleflight[T]` cache: `Options{MaxEntries, DetachedTimeout, Clone}`, `Get`/`Set`/`GetOrLoad`/`Len`, expires-on-read, earliest-expiry eviction, coalesced concurrent misses, errors not cached; shared by response cache, Tempo trace/rejected caches, and K8s inventory caches. |
| `backend/internal/clients/httpclient/client.go` | `[BUILT]` | Shared `http.Client` (`30s` timeout), `GetJSON[T]` (2xx status guard + JSON decode), `ProbeHealth`; used by Prometheus, Loki, and Tempo clients. |
| `backend/models/config.go` | `[BUILT]` | Defaults (`DefaultNamespace="default"`, `DefaultCluster="default"`, `DefaultWindow="5m"`), `UISettings`, `ThresholdSettings` (8 fields), `DisplaySettings` (3 toggles), `Baseline`, `HealthResponse`. |
| `backend/models/observability.go` | `[BUILT]` | Provenance constants (`SourceMetrics`, `SourceClientObserved`, `SourceTraces`, `SourceEstimated`) and wire structs: `Topology`, `Node`, `Edge` (with `rpcServices`/`serverAddresses`), `Service`, `Endpoint`, `Trace`, `Span`, `TraceLogs` (`services`, `startNS`, `endNS`, `truncated`, `limit`, `entries`), `LogEntry`, `LogVolumeBucket`, `KubernetesEvent`, `ClusterInfo`, `PodInfo` (with `images`), `PVCInfo`, `Incident`, `IncidentEvidence`, `ServiceMetricsPoint`, `LatencyHeatmapSeries`, `DeploymentRollout`, `ServiceTimeSeries`. |
| `backend/internal/storage/badger.go`, `domain.go` | `[BUILT]` | Embedded BadgerDB wrapper (`NewStore`, `Close`, `Set`, `SetWithTTL`, `Get`, `SetBatch`, `List`, `IterateValues`, `RunValueLogGC`, `DefaultRetentionTTL = 7d`; unused `Delete` helper removed); domain persistence for UI settings, baselines (batch save + sorted reads), K8s Events (dual-write event + inverted-time index, ordered index scan with legacy fallback), and incidents. |
| `backend/internal/clients/k8s/client.go`, `inventory.go` | `[BUILT]` | `client-go` client + `Inventory` read seam (`GetClusterInfo`, `GetNamespaces`, `GetPods`, `GetPersistentVolumeClaims`, `GetServicePortProtocols`, `GetDeclaredServiceEndpoints`, `GetNamespaceInventory`, `GetDeploymentRollouts`). 12s `cache.TTLSingleflight` caches for pods/services/rollouts; `GetDeploymentRollouts` builds revision markers with image diff summaries; `WatchWarningEvents`/`WatchAllWarningEvents` upsert on Add+Update; `IsSystemNamespace` honors `SYSTEM_NAMESPACES` override (default excludes `kube-system`, `kube-public`, `kube-node-lease`, `monitoring`); protocol/workload/event extractors. |
| `backend/internal/clients/prometheus/client.go`, `queries.go`, `timeseries.go` | `[BUILT]` | PromQL HTTP client via `httpclient`; `MetricsReader` seam (`Query`, `QueryRange`, `FetchWorkloadRED`, `FetchEdgeTelemetry`, `FetchEndpointTelemetry`, `FetchNamespaceEndpointMetrics`, `FetchServiceTimeSeries`, `FetchPodResources`, `FetchClusterResources`, `GetServiceLanguages`); `WithEvalTime` for historical evaluation; `FetchEndpointTelemetry` fans out its ~15 queries + RPC branches in parallel (`FetchParallel`/`fetchParallelWithErrors`/`wg.Go`); `timeseries.go` adds RED trend points, histogram-bucket latency heatmap, and `ResolveServiceSeriesStep`; `ParseMetricEntries`, `FiniteMetricValue`, `BuildServiceLookup`/`RegisterServiceLookupNames`. |
| `backend/internal/clients/loki/client.go` | `[BUILT]` | Loki HTTP client via `httpclient`; `QueryRange`, `QueryRangeWithDirection` (forward/backward windows), `BuildLogQL`, `BuildLogQLForPods`, `BuildLogQLForServices`, `ResolveLogVolumeStep`, `GetLogVolumeWithPods`, `Health`, `normalizeLogLine` (unwraps Fluent Bit JSON envelopes). |
| `backend/internal/clients/tempo/client.go`, `enrich.go` | `[BUILT]` | Tempo HTTP client via `httpclient`; `SearchTracesWithOptions` (`namespace`, `serviceName`, `targetService`, `operation`, `sort`, `status`, `minDuration`, time range) with TraceQL + tag fallback, oversampling (`max(limit*6, 120)`), health-probe filter; `GetTrace` with shared `cache.TTLSingleflight` trace/rejected caches (`45s` TTL) + `reparentOrphanSpans` + `enrichGenericRPCNames`; `SampleRootTraces`, `WarmServiceLanguages`, language voting. |
| `backend/internal/services/topology.go`, `topology_nodes.go`, `topology_flows.go`, `topology_metrics.go`, `workload_red.go` | `[BUILT]` | Builds `Topology` from K8s cached inventory + parallel Prometheus queries; `AggregateWorkloadRED` gives deduplicated, rate-weighted service RED and 10s histogram-peg guard; corrects client RPC targets via `rpc_method`; synthesizes `external`/`cross-namespace`/scaled-to-zero nodes; deterministic hashed `Edge.ID`s; `weakerSource` provenance. |
| `backend/internal/services/baseliner.go` | `[BUILT]` | Namespace-scoped `rate`, `error_rate`, `latency_{p50,p95,p99}` baselines per service (`/`) and per HTTP/gRPC endpoint (`ep:<endpoint>`) with 7d TTL and atomic batch writes. `BaselineOptions{Force}` controls recalculation: default (non-force) freezes services with active/acknowledged RED incidents and EWMA-smooths (`alpha=0.2`) against existing values; `force=true` writes raw latest values. |
| `backend/internal/services/detector.go`, `detector_metrics.go` | `[BUILT]` | Statistical anomaly & SLO breach detector (30s ticker + on-demand scan) using thresholds loaded from persisted UI settings: evaluates RED breaches (`error_rate`, `latency_p95`, relative `latency_regression` against baselines), `pod_crash`, `oom_killed`, `probe_unhealthy`, `cpu_saturation`, `memory_saturation`, `pvc_pending`, and K8s Warning events; tracks caller-side evidence and auto-resolves stale incidents. |
| `backend/internal/api/routes.go`, `validation.go`, `handlers*.go`, `languages.go` | `[BUILT]` | Gin `/api/v1` router, CORS, gzip, `mutationAuth`, **21 route handlers** (16 GET + 5 mutation), bounded 5s singleflight response cache (`128` entries) on `/topology`, `/services`, `/services/:name/metrics`, `/health?probe=readiness`, `respondInternalError` (logs cause, returns generic 500), `X-Telemetry-Warning` header for degraded endpoint telemetry, 5m baseline auto-recalc (`5m/15m/1h`, non-force), 30s detector ticker, language merge (`target_info` > Tempo). |
| `frontend/src/App.tsx`, `main.tsx`, `index.css`, `index.html` | `[BUILT]` | Workbench shell, lazy-loaded 8-tab view switcher gated by `configReady`, Tailwind 4 OKLCH dark-only tokens (`frontend/design.md`). |
| `frontend/src/context/AppContext.tsx`, `useApp.ts`, `lib/urlState.ts`, `hooks/useUrlQueryState.ts` | `[BUILT]` | Global state + validated hash router (`#/<tab>?k=v`, `#/trace/<id>?k=v`): global `ns`/`win`/`from`/`to` validated and synced, per-view filter state synced via `useUrlQueryState` (`history.replaceState`), deep-link helpers, toast state and local `persistToasts` preference. |
| `frontend/src/hooks/usePolledResource.ts`, `services/api.ts` | `[BUILT]` | `usePolledResource` coordinates `AbortController` cancellation, request sequence guards, and non-blanking background refresh with visible errors; `services/api.ts` single HTTP facade for all 21 `/api/v1/*` routes, passes `AbortSignal`, `fetchMutation` reads `sessionStorage` token and prompts on `401`. |
| `frontend/src/lib/thresholds.ts`, `logPatterns.ts`, `logs.ts`, `incidentGrouping.ts`, `format.ts`, `types/api.ts` | `[BUILT]` | Centralized threshold defaults/resolution/classification, shared log failure patterns, JSON-aware log unwrapping + severity classification (`ERROR/WARN/INFO/DEBUG`), error-detail extraction, normalization/dedup grouping, strict identifier regexes, CSV/JSON/TXT export formatters (CSV formula escaping), topology cascade + root-cause incident clustering, TypeScript contracts mirroring all Go wire structs. |
| `frontend/src/components/topology/{DependencyGraph,ServiceNode,NodeDetailPanel,EdgeDetailPanel}.tsx`, `lib/topologyCascade.ts` | `[BUILT]` | React Flow + dagre LR/TB dependency graph with `Lock layout` toggle, compact/hover edge labels, `Inbound`/`Outbound`/`Egress` role labeling, multi-chain cascade attribution & flow isolation strip, search neighborhood focus, selected-edge detail panel (flow metrics, RPC services, server addresses, endpoint hit targets), endpoint drawer, `Caller: <caller>` & expanded error/timeout log pivots. |
| `frontend/src/components/services/{ServicesView,ServiceRedCharts,EndpointList,BaselinesModal}.tsx` | `[BUILT]` | Service RED table (threshold coloring + provenance-aware sources), inline endpoint quantiles, BadgerDB per-endpoint & service baselines modal + recalculate trigger; expandable per-service RED charts from `GET /services/:name/metrics` (request rate, error rate, p50/p95/p99 latency, histogram latency heatmap grid, deployment rollout revision markers with image-diff popovers, custom-range support). |
| `frontend/src/components/traces/{TracesView,TraceWaterfall,TraceFlameGraph,SpanDetail,TraceLogsPanel}.tsx` | `[BUILT]` | URL-synced trace search (`service`, `targetService`, `operation`, `sort`, `status`, `minDuration`, `limit`, custom range, 16–32 hex Trace ID lookup), waterfall (clock-skew clamp, cycle-safe subtree collapse, baseline P95 markers & `N.Nx p95` badges, `>=500ms` empty-gap compression, zoom minimap), flame graph, cascade origin/culprit attribution, multi-service trace logs modal (`TraceLogsPanel`), inferred badges. |
| `frontend/src/components/logs/{LogsView,LogEntryRow}.tsx`, `components/common/AccessibleCombobox.tsx` | `[BUILT]` | URL-synced Loki log viewer (`pod`, `q`, `limit`, `raw`, `dedupe`, `view`, `lvl`): interactive log-volume/error-spike histogram, unified workload/service combobox, keyword presets/recent search, severity filters with counts, error-detail rendering, pattern dedupe/grouping, interleaved vs by-pod modes, raw/JSON unwrap, export TXT/JSON/CSV, 2s live tail with pause, upstream caller fallback; `FilterCombobox.tsx` replaced by `AccessibleCombobox`. |
| `frontend/src/components/events/EventsView.tsx`, `cluster/{ClusterView,PodDetailModal}.tsx` | `[BUILT]` | Persisted Warning Events table filtered client-side by `timeWindow`/custom range with window/live counts and per-event `Logs` drilldown; Cluster summary (pods, restarts, CPU/Mem, PVCs), Pod table with usage/limits, Pod detail modal. |
| `frontend/src/components/incidents/IncidentsView.tsx` | `[BUILT]` | Live Statistical Incident Center fed by `/api/v1/incidents` with URL-synced filters (`status`, `severity`, `q`, `view`), topology-aware root-cause clusters (`groupIncidentsByRootCause`: origin path, blast radius, callers, propagated symptoms) or flat list, `Scan Now`, `Acknowledge`, `Resolve`, evidence metrics/baselines, and pivots to `Logs`, `Caller logs`, `K8s Events`, `Tracing`, and `Baselines`. ML anomalies & LLM RCA reports remain `[PLANNED]`. |
| `frontend/src/components/settings/SettingsView.tsx` | `[BUILT]` | Persists 8 thresholds (RED + CPU/Mem, validated `warning < critical`, ratio `<= 1`, latency `<= 300s`) and 3 display toggles (`showAnnotations`, `showProtocolStats`, `showK8sMetadata`) via `PUT /config`; wired into Topology, Services, Endpoints, Cluster, Logs, and SpanDetail; `theme` remains dark-only. |
| `frontend/tests/*.test.ts` | `[BUILT]` | Node test runner (`ts-loader.mjs`) suites: trace waterfall helpers, code-health/shared patterns, and competitor features (thresholds, log classification/export, URL state, incident grouping); 23 passing tests. |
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
   - `obi` DaemonSet (`deploy/k8s/collection/obi-daemonset.yaml`) instruments all non-system namespaces (`k8s_namespace: "*"` excluding system namespaces in `deploy/k8s/collection/obi-configmap.yaml`), exports RED & `obi_network_flow_bytes_total` + `target_info` metrics on `:8999` (scraped every `15s` via `obi-servicemonitor.yaml`), and exports OTLP/HTTP traces with `OTEL_EBPF_BPF_CONTEXT_PROPAGATION=all` to `tempo.monitoring.svc.cluster.local:4318/v1/traces`.
   - Fluent Bit tails container logs and ships them to `loki.monitoring.svc.cluster.local:3100` with labels `job=fluentbit`, `kubernetes_namespace_name`, `kubernetes_pod_name`, `kubernetes_container_name`.
   - On backend startup (`backend/cmd/server/main.go`), a scoped `corev1.Event` informer watches all user namespaces (`WatchAllWarningEvents` when `OBSERVED_NAMESPACES` is unset/`*`) or configured namespaces (`WatchWarningEvents`), and upserts `Type=="Warning"` events on **both** `AddFunc` and `UpdateFunc` via `store.UpsertK8sEvent`, which writes both `event:k8s:<namespace>:<uid>` and the inverted-timestamp index `event:k8s_idx:<namespace>:<invTs>:<uid>` (7-day TTL each).
2. **Dependency Graph, Service RED & Time-Series (`[BUILT]`):**
   - `GET /api/v1/topology` uses the shared 5s `cache.TTLSingleflight` body cache, calls `TopologyService.GetTopology`, which fetches cached pods/inventory and runs parallel PromQL queries via `prometheus.FetchParallel` for HTTP/gRPC/DB rates, network flows, edge errors, callers, and server latencies; `WithEvalTime` evaluates historical custom ranges. Unknown targets become `cross-namespace` (`<ns>/<svc>`) or `external` (`external:<name>`) nodes; unmeasured edge rates fall back to peer rates labeled `estimated`; `Edge.ID`s are deterministic SHA-256 hashes of `(source, target)`; node `LatencyP95` prefers server latency unless pegged `>= 10.0s` while caller-observed latency is `< 5.0s`.
   - `GET /api/v1/services` uses the 5s singleflight cache, triggers throttled (2m) async `LanguageCatalog.WarmAsync`, reads pods/protocols via `GetNamespaceInventory`, runs `FetchWorkloadRED` (plus `GetServiceLanguages`) and aggregates via `services.AggregateWorkloadRED` (rate-weighted error rate, deduped duplicates, 10s peg guard), borrowing missing rates from topology edges (`enrichMissingServiceRatesFromTopology`), then merges runtime languages (`target_info` > Tempo vote).
   - `GET /api/v1/services/:name/endpoints` calls `FetchEndpointTelemetry` (parallel Prometheus fan-out) and fills gaps from K8s declared service endpoints; Prometheus failure adds `X-Telemetry-Warning: metrics unavailable` instead of failing the request.
   - `GET /api/v1/services/:name/metrics` (5s singleflight cache) runs `FetchServiceTimeSeries` and `GetDeploymentRollouts` concurrently and returns `ServiceTimeSeries` (RED points, latency heatmap, rollout markers with image diffs); upstream query failures are logged and surfaced as `metricsError: "upstream metrics query failed"`.
3. **Trace Search, Inference Repair & Waterfall/Flamegraph/Log Correlation (`[BUILT]`):**
   - `GET /api/v1/traces` validates `namespace` (optional, allowlist-checked), `serviceName|service`, `targetService`, `operation`, `sort` (`newest`, `oldest`, `duration_desc`, `duration_asc`, `spans_desc`, `spans_asc`, `errors_first`), `status` (`error|ok|unset`), `limit` (`1..100`, default `20`), `window` (`1m..24h`) or `start`/`end` Unix seconds (max 30d), and `minDuration|minDurationMs`; calls `tempoClient.SearchTracesWithOptions` (TraceQL with legacy tag fallback, oversamples `max(limit*6, 120)` candidates, filters health probes, bounds uncached enrichment fetches, fetches span details with 8 workers).
   - `tempo.Client.GetTrace` checks HTTP status codes, normalizes OTLP JSON spans, derives error status from OTLP status + HTTP/gRPC/error attributes, runs `reparentOrphanSpans` (attaching orphan client spans to same-service hosting spans by time adjacency and setting `ParentInferred: true`), runs `enrichGenericRPCNames` (copying `rpc.method` from paired opposite-kind spans when generic, setting `RPCNameInferred: true` + `kubevision.rpc_method_inferred="true"`), and votes on `telemetry.sdk.language`. Trace and structurally-rejected results share bounded 45s `cache.TTLSingleflight` caches. `TraceWaterfall.tsx` overlays historical P95 baselines (`Baselines: On/Off`, dashed tick + `N.Nx p95` badges) and collapses `>=500ms` empty context-reuse gaps (`computeTimelineLayout`).
   - `GET /api/v1/traces/:trace_id/logs` resolves participant services/pods across namespaces, queries Loki forward over the core `[minStart, maxEnd]` window first and then pads `[-2s, +3s]` within budget (`limit=300`), maps pods to `WorkloadName`, returns chronological `TraceLogs` with `services`, `startNS`, `endNS`, `truncated`, `limit`, and `entries`.
4. **Logs, Baselines, Cluster & Config (`[BUILT]`):**
   - `GET /api/v1/logs` resolves requested `pod`/`extraPods`/service targets to exact Kubernetes pods (falling back to service selectors), queries Loki (`BuildLogQLForPods`/`BuildLogQLForServices`, `normalizeLogLine` JSON unwrap, default last 1h in Unix ns); `GET /api/v1/logs/volume` resolves bucketing via `ResolveLogVolumeStep`, returns total/error buckets and `X-Log-Volume-Step-Seconds`.
   - `StartBaselineAutoRecalc` (`routes.go`) calculates `rate`, `error_rate`, and `latency_{p50,p95,p99}` every `5m` for `["5m", "15m", "1h"]` across active namespaces (service `/` and per HTTP/gRPC endpoint `ep:<endpoint>`) using non-force EWMA smoothing and freezing services with active/acknowledged RED incidents; keys `baseline:<ns>:<svc>:...` have 7d TTL. `POST /api/v1/baselines/recalculate` accepts `?force=false` for the same guarded mode (default `force=true` writes raw values).
   - `GET /api/v1/cluster` returns K8s version, node readiness, namespace pods + PVCs, pod usage/limits, and cluster totals, running pod-resource and cluster-resource Prometheus fetches after the K8s reads; `GET /api/v1/events` reads the inverted-time index newest-first (limit-bounded, UID-deduped, legacy fallback), optionally filtered by `start`/`end` Unix seconds.
   - `App.tsx` waits for `configReady` (`GET /api/v1/config`) before mounting data views; `AppContext` syncs active tab/trace ID and global query params with `window.location.hash`; views use `usePolledResource` for abortable refreshes.
5. **Statistical Incident Detection & Lifecycle (`[BUILT]`):**
   - `StartDetector` scans every `30s` (`POST /api/v1/incidents/scan` triggers on demand) using thresholds loaded from `UISettings` (`currentThresholds`) across RED signals, baselines (`latency_regression`), K8s pods (`pod_crash`, `oom_killed`, `probe_unhealthy`), cAdvisor/KSM saturation (`cpu_saturation`, `memory_saturation`, `pvc_pending`), and Warning events (`k8s_warning`), recording `CallerService` evidence on client-observed errors and auto-resolving cleared active incidents while preserving `acknowledged` status until recovery. `IncidentsView` groups incidents by root cause using topology cause chains + caller evidence.

### 2.2 BadgerDB Schema (`[BUILT]`)

Owned solely by `backend/internal/storage` (`NumVersionsToKeep(1)`, 5m `RunValueLogGC`):

| Key Pattern | Value Type | TTL | Writer / Reader |
|---|---|---|---|
| `config:ui_settings` | `models.UISettings` JSON | None | `PUT /config` / `GET /config` (`handlers_config.go`) |
| `baseline:<ns>:<service>:<metric>:<window>` | `models.Baseline` JSON | 7d (`DefaultRetentionTTL`) | `Baseliner.CalculateBaselinesWithOptions` / `GetBaselines` (`baseliner.go`), `Detector` (`detector.go`) |
| `baseline:<ns>:<service>:ep:<endpoint>:<metric>:<window>` | `models.Baseline` JSON | 7d (`DefaultRetentionTTL`) | `Baseliner.CalculateBaselinesWithOptions` / `GetBaselines` (`baseliner.go`) |
| `event:k8s:<namespace>:<uid>` | `models.KubernetesEvent` JSON | 7d (`DefaultRetentionTTL`) | `store.UpsertK8sEvent` (K8s Warning informer) / `Detector` |
| `event:k8s_idx:<namespace>:<invertedTimestamp>:<uid>` | `models.KubernetesEvent` JSON | 7d (`DefaultRetentionTTL`) | `store.UpsertK8sEvent` / `store.ListK8sEvents` (`GET /events`, legacy fallback to `event:k8s:` prefix) |
| `incident:stat:<ns>:<service>:<rule>` | `models.Incident` JSON | 7d (`DefaultRetentionTTL`) | `Detector.ScanNamespace` / `ListIncidents` / `UpdateIncidentStatus` (`detector.go`, `handlers_incidents.go`) |

### 2.3 HTTP API Contract (`[BUILT]`)

Base path: `/api/v1` (`backend/internal/api/routes.go` — **21 route handlers**: 16 GET + 5 mutation). Middleware stack: `gin.Logger` → `gin.Recovery` → `corsMiddleware` → `gzip.DefaultCompression` → `mutationAuth`. Error envelope: `{"error": "<message>"}`. Validation failures return descriptive `400`s; unexpected failures are logged server-side with request context and return `500 {"error":"internal server error"}` without upstream URLs or dependency details. Cross-origin clients can read `X-Log-Volume-Step-Seconds` and `X-Telemetry-Warning`.

| Method & Path | Auth | Params / Body | Response Shape | Notes |
|---|---|---|---|---|
| `GET /api/v1/health` | None | `?probe=readiness` | `models.HealthResponse` (`status`, `prometheus`, `loki`, `tempo`, `k8s`) | Plain request returns `200` (liveness) with `status: "degraded"` on dependency failure; `?probe=readiness` returns `503` when degraded. Fields are `ok`, `error`, `not connected` (K8s: `<name> <version>`); raw probe errors are logged only. 5s context. |
| `GET /api/v1/topology` | None | `?namespace`, `?window` or `start`/`end` (Unix sec) | `models.Topology` (`{nodes, edges}`) | 5s singleflight body cache; empty `{nodes:[], edges:[]}` if `k8sClient == nil`. |
| `GET /api/v1/services` | None | `?namespace`, `?window` or `start`/`end` | `models.Service[]` | 5s singleflight body cache; workload RED + topology borrowing; `[]` if `k8sClient == nil`. |
| `GET /api/v1/services/:name/endpoints` | None | `:name` (`validServiceName`), `?namespace`, `?window` or `start`/`end` | `models.Endpoint[]` | Parallel Prometheus fan-out; failure sets `X-Telemetry-Warning: metrics unavailable` and still returns K8s-derived endpoints. |
| `GET /api/v1/services/:name/metrics` | None | `:name`, `?namespace`, `?window` or `start`/`end` | `models.ServiceTimeSeries` (`points`, `heatmap`, `markers`, `markersAvailable`, `metricsError`) | 5s singleflight cache; `FetchServiceTimeSeries` + `GetDeploymentRollouts` run concurrently; `metricsError` is a stable sanitized message (`upstream metrics query failed`). |
| `GET /api/v1/services/:name/baselines` | None | `:name`, `?namespace`, `?window` (validated) | `models.Baseline[]` (empty `[]`) | Scans Badger `baseline:<ns>:<name>:`; filters by `window` if provided; sorted. |
| `POST /api/v1/baselines/recalculate` | Bearer (if `API_TOKEN` set) | `:name` n/a, `?namespace`, `?window`, `?force=false` | `{"status":"ok","message":"baselines recalculated"}` | Default `force=true` writes raw current values; `force=false` freezes services with active/acknowledged RED incidents and EWMA-smooths existing baselines. |
| `GET /api/v1/traces` | None | `?namespace` (allowlist), `serviceName\|service`, `targetService`, `operation` (≤128), `sort` (`newest`, `oldest`, `duration_desc`, `duration_asc`, `spans_desc`, `spans_asc`, `errors_first`), `status` (`error\|ok\|unset`), `limit` (`1..100`, def `20`), `window` (`1m..24h`) or `start`/`end` (Unix sec, ≤30d), `minDuration\|minDurationMs` | `models.Trace[]` | Cluster-wide when namespace omitted; TraceQL + tag fallback; filters health probes; excludes `>12` parentless spans. |
| `GET /api/v1/traces/:trace_id` | None | `:trace_id` (`^[a-fA-F0-9]{32}$`) | `models.Trace` | Repaired & enriched spans; bounded 45s trace cache. |
| `GET /api/v1/traces/:trace_id/logs` | None | `:trace_id` (32 hex), `?namespace` | `models.TraceLogs` (`traceId`, `services`, `startNS`, `endNS`, `truncated`, `limit`, `entries`) | Queries Loki forward across all trace services/pods/namespaces in `[minStart-2s, maxEnd+3s]`, limit 300, chronological. |
| `GET /api/v1/logs` | None | `?namespace`, `pod`, `extraPods` (comma list ≤16), `filter` (regex ≤256), `limit` (`1..500`, def `100`), `start`/`end` (Unix ns, def last 1h) | `models.LogEntry[]` | Workload targets resolve to exact pods, falling back to service selectors; `filter` compiled with `(?i)`. |
| `GET /api/v1/logs/volume` | None | `?namespace`, `pod`, `service`, `window` (≤7d), `start`/`end` (Unix sec, def last 15m), `step` (`1s..24h`) | `models.LogVolumeBucket[]` | Returns `[]` if `lokiClient == nil`; sets `X-Log-Volume-Step-Seconds`; auto-steps `15s`/`30s`/`1m`/`5m`. |
| `GET /api/v1/config` | None | — | `models.UISettings` | Falls back to defaults on Badger miss; sanitizes invalid/non-allowlisted `namespace` and invalid `timeWindow`. |
| `PUT /api/v1/config` | Bearer (if `API_TOKEN` set) | Body: `models.UISettings` JSON | `models.UISettings` | Validates `namespace` (DNS-1123 + allowlist), `timeWindow`, `theme` (`dark\|light`, default `dark`), `refreshInterval` (`0` or `5..3600`), thresholds (finite; `0 < warning < critical <= 1` for ratios; latency `<= 300s`). |
| `GET /api/v1/cluster` | None | `?namespace` | `models.ClusterInfo` | Returns `Name:"unknown", Status:"k8s not connected"` if `k8sClient == nil`; pods/PVCs + parallel Prometheus pod/cluster resources. |
| `GET /api/v1/namespaces` | None | — | `string[]` | Dynamic cluster user namespaces sorted with default first (`FilterUserNamespaces`); static allowlist otherwise. |
| `GET /api/v1/events` | None | `?namespace`, `limit` (`1..500`, def `100`), `start`/`end` (Unix sec) | `models.KubernetesEvent[]` | Newest-first inverted-time index scan (UID-deduped) with legacy prefix fallback; `start`/`end` filtering is applied after the limit-bounded read. |
| `GET /api/v1/incidents` | None | `?namespace\|all`, `?status` (`active\|acknowledged\|resolved`), `?severity` (`warning\|critical`), `?limit` (`1..500`, def `100`) | `models.Incident[]` | Lists persisted statistical incidents sorted active-first, newest-first. |
| `POST /api/v1/incidents/scan` | Bearer (if `API_TOKEN` set) | `?namespace&window` | `models.IncidentScanResponse` (`{status, incidents}`) | Runs synchronous `Detector.ScanNamespace` with persisted thresholds. |
| `POST /api/v1/incidents/:id/acknowledge` | Bearer (if `API_TOKEN` set) | `:id` (`<ns>:<svc>:<rule>`) | `models.Incident` | Marks incident `acknowledged`; preserved across scans until resolved. |
| `POST /api/v1/incidents/:id/resolve` | Bearer (if `API_TOKEN` set) | `:id` (`<ns>:<svc>:<rule>`) | `models.Incident` | Marks incident `resolved` with `resolvedAt` timestamp. |

### 2.4 Environment Variables & Defaults (`[BUILT]`)

| Variable | Default (`main.go` / `vite.config.ts`) | Notes |
|---|---|---|
| `PORT` | `8090` | Go HTTP listen port (`scripts/all.sh` & `dev-up.sh` also assume `8090`). |
| `KUBEVISION_MODE` | Auto (`production` if `KUBERNETES_SERVICE_HOST` set, else `development`) | Must be `development` or `production`. |
| `LISTEN_HOST` | `127.0.0.1` (dev) / `0.0.0.0` (prod) | Override bind address. |
| `API_TOKEN` | `""` (dev) | Required `>= 32` chars with no leading/trailing whitespace in `production`; protects non-GET/HEAD/OPTIONS routes. |
| `CORS_ALLOWED_ORIGINS` | `""` | Comma-separated exact origins; if empty, allows `http(s)://localhost[:port]` & `127.0.0.1[:port]`. |
| `PROMETHEUS_URL` | Required in production; dev default `http://localhost:9090` | Local dev scripts port-forward `:9090`. |
| `LOKI_URL` | Required in production; dev default `http://localhost:3100` | Local dev scripts port-forward `:3100` to `svc/loki-gateway:80`. |
| `TEMPO_URL` | Required in production; dev default `http://localhost:3200` | Local dev scripts port-forward `:3200`. |
| `DB_PATH` | `./data/kubevision` | BadgerDB directory (`0755`). |
| `OBSERVED_NAMESPACE` | `default` | Must be included in `OBSERVED_NAMESPACES` if both are set; dev scripts export `boutique` for the demo app. |
| `OBSERVED_NAMESPACES` | Empty / `*` (dynamic cluster-wide user namespaces) | Comma-separated DNS-1123 allowlist, or unset/`*` for cluster-wide user namespace discovery via K8s API. |
| `SYSTEM_NAMESPACES` | Excludes `kube-system`, `kube-public`, `kube-node-lease`, `monitoring` | Optional comma-separated override used by `k8s.IsSystemNamespace` for namespace filtering. |
| `CLUSTER_NAME` | `default` | Display name in `ClusterInfo` and `HealthResponse.k8s`. |
| `FRONTEND_DIR` | `../frontend/dist` | Static SPA mount if directory exists. |
| `VITE_API_TARGET` | `http://localhost:8090` | Vite dev `/api` proxy (`frontend/vite.config.ts`). |

---

## 3. Invariants (DO NOT BREAK)

1. **Zero-Required-App-Changes & OBI Propagation Rules:**
   - Observed workloads must never require code changes or sidecars (`PRD.md:7`, `docs/architecture.md:7`).
   - Do **not** set `OTEL_EBPF_PROMETHEUS_EXTRA_RESOURCE_ATTRIBUTES` in `deploy/k8s/collection/obi-daemonset.yaml` (documented startup panic on OBI 0.15.2+).
   - While OBI is the sole span producer, `OTEL_EBPF_BPF_CONTEXT_PROPAGATION=all` and `OTEL_EBPF_KUBE_METADATA_ENABLE=true` are required (`obi-daemonset.yaml`). When OTel SDK instrumentation is active on any workload (user-supplied or UI-toggled), OBI must gate it generically via pod label (`kubevision.io/tracing=sdk` → `exports: ["metrics"]`) and SDKs must set `OTEL_METRICS_EXPORTER=none` so OBI keeps owning RED metrics without duplicate spans or `exclude_otel_instrumented_services` metric suppression.
2. **Evidence Provenance & Absent ≠ Zero:**
   - Every rate/latency (and endpoint error rate) carries a provenance tag (`metrics`, `client-observed`, `traces`, `estimated`); unmeasured values stay `0`/`undefined` with empty source (`models/observability.go`, `handlers_test.go`).
   - Topology node aggregation (`topology.go`, `topology_metrics.go`) must continue using `weakerSource()` so borrowed/estimated edges never masquerade as direct Prometheus measurements; `AggregateWorkloadRED` must keep rate-weighted error aggregation and deduplication.
   - Heuristic trace repairs (`ParentInferred`, `RPCNameInferred` + `kubevision.rpc_method_inferred`) must stay explicitly flagged and rendered distinctly in `TraceWaterfall.tsx`, `TraceFlameGraph.tsx`, and `SpanDetail.tsx`.
3. **OBI Metric & Datastore Latency Guards:**
   - OBI 0.15+/1.0 does not emit `service_name` as a metric label on RED series; PromQL queries must group by `k8s_owner_name` alongside `service_name` and resolve via `prometheus.MetricServiceName()`.
   - **Never** wire `db_server_operation_duration_seconds_*` for datastore latency: on persistent connections it pairs request N with response N+1 (`~320ms` vs `0.16ms` actual). Datastore latency must come from caller-side `db_client_*` labeled `SourceClientObserved`.
   - Preserve the `>= 10.0s` Prometheus histogram-boundary extrapolation peg guard (`topology.go`, `handlers_services.go`, `workload_red.go`).
4. **Unit Discipline Across API Boundaries:**
   - Prometheus latencies = **seconds** (frontend multiplies `* 1000`); Tempo `Trace.DurationMs` = **ms**; `Span.StartTime`/`Duration` = **nanoseconds**; `/logs` `start`/`end` = **Unix nanoseconds** (`BigInt` in `LogsView.tsx`); `/logs/volume` and `/events` `start`/`end` = **Unix seconds**; `ServiceTimeSeries` `startSec`/`endSec`/`stepSec` and `timestamp`/`timestamps` = **seconds**; `/logs/volume` step advertised via `X-Log-Volume-Step-Seconds`.
5. **BadgerDB Ownership, TTLs & Informer Upserts:**
   - Go Hub is the single BadgerDB writer; shutdown must follow `srv.Shutdown` → `cancelRun()` → `background.Wait()` → `store.Close()` so GC/informers/baseliner never write to a closed DB.
   - `RunValueLogGC` must continue ignoring `badger.ErrNoRewrite`.
   - `WatchWarningEvents` must upsert on **both** `AddFunc` and `UpdateFunc` because Kubernetes increments `.Count` on existing Event objects during crash loops; `UpsertK8sEvent` must keep the pretty event key and inverted-time index in sync via batch write.
6. **Frontend Stability & Honesty:**
   - `App.tsx` must keep gating data views on `configReady` so views do not double-fetch before persisted `namespace`/`timeWindow` load.
   - `DependencyGraph.tsx` must recompute dagre layout only when `structureKey` changes, preserving user-dragged positions during metric refreshes.
   - Background polls (`usePolledResource`/`refreshCount`) must not blank views, must abort stale requests (`AbortController` + request sequence guards), and must not suppress refresh errors once data exists; `IncidentsView.tsx` must never render fabricated data without explicit simulation labeling (`frontend/design.md`).
   - URL state (`lib/urlState.ts`, `useUrlQueryState`) must validate untrusted hash/query values and keep global `ns`/`win`/`from`/`to` parameters separate from view-local filter params.
7. **API Security & SPA Routing Separation:**
   - `noRouteHandler` must keep returning `404 JSON` for `/api` and `/api/*` so typos never return `200 index.html`.
   - Production startup must keep enforcing `len(API_TOKEN) >= 32`, explicit telemetry URLs (`resolveTelemetryEndpoints`), constant-time bearer comparison (`routes.go`), exact-origin CORS, and PromQL/LogQL input quoting/validation (`validation.go`, `prometheus.serverAddressPattern`, `loki.BuildLogQL*`).
   - Handlers must never return raw upstream client errors (`err.Error()` from Prometheus/Loki/Tempo/K8s HTTP calls) in response bodies; unexpected failures go through `respondInternalError` (log server-side, return generic `{"error":"internal server error"}`), and health/metrics component fields stay sanitized.

---

## 4. Remaining Scope (`[PARTIAL]` / `[PLANNED]`)

| Feature / Component | Tag | What Remains & How It Hooks Into Existing Code |
|---|---|---|
| **Settings Thresholds & Theme** | `[PARTIAL]` | `SettingsView.tsx` thresholds (RED + CPU/Mem, centralized in `lib/thresholds.ts` with validation) and `display` (`showProtocolStats`, `showK8sMetadata`, `showAnnotations`) are wired into UI views; only `UISettings.theme` remains inert (`index.html` dark-only). |
| **Baseline Auto-Recalc Window Parity** | `[PARTIAL]` | Namespace-scoped service + per-endpoint baselines (`rate`, `error_rate`, `latency_{p50,p95,p99}`), EWMA smoothing/active-incident freeze, `latency_regression` detection, and `TraceWaterfall.tsx` P95 overlay + `>=500ms` gap compression are `[BUILT]`. Auto-recalc still runs `5m/15m/1h` (`handlers.go`) vs 7 UI windows (other windows populate via `POST /baselines/recalculate`). |
| **Read Auth & RBAC** | `[PLANNED]` | `mutationAuth` skips all `GET`s even when production binds `0.0.0.0`. **Decided:** defer read auth and 3-role RBAC (`UserProfile`: Administrator, SRE Lead, Developer in `../kubevision-extra/KubeVision_AI_SRS_3.pdf`) until the core ML/Gateway/RCA product is complete. |
| **2-Stage ML Pipeline (Python)** | `[PLANNED]` | Deterministic statistical signature & SLO breach detection is `[BUILT]` in Go Hub (`detector.go`). Remaining: Python Stage 1 Isolation Forest (`>0.75` screen, `>0.92` fast-track) + Stage 2 LSTM Autoencoder (`z-score` gate) (`PRD.md:41-44`, `docs/architecture.md:178-186`) posting `AnomalyEvent`s to Go Hub Gateway. |
| **Prophet Continuous Forecaster (Python)** | `[PLANNED]` | Implement pull-based Prophet service: hourly `fit()` + 5–15m `predict()` over Prometheus `query_range` (`docs/architecture.md:188-193`). Hook: POST forecast payloads to Go Hub for BadgerDB `forecast:*` storage and Cluster/PVC capacity warnings. |
| **Go Hub Gateway (`internal/gateway`), Redis & KEDA** | `[PLANNED]` | Create `backend/internal/gateway` implementing 5-step pipeline (validate → Redis 300s TTL dedupe → rate-limit → prioritize using `TopologyService` blast radius → persist `event:anomaly:*` in BadgerDB & `XADD` to Redis Stream), add Redis client to `backend/go.mod`, add ingest endpoints + WebSocket/SSE stream in `backend/internal/api/routes.go` (wire contract deferred to Phase 2), and add Redis + KEDA `ScaledObject` manifests under `deploy/`. |
| **LangGraph Multi-Agent RCA Runtime (Python)** | `[PLANNED]` | Consume Redis Stream events; hybrid supervisor fans out to 4 subagents (Network → Tempo, Metrics → Prometheus, Log → Loki, K8s Event → Prometheus KSM + Go Hub `/api/v1/events`), enforces `>=3/4` Reflection Gate, generates Markdown `RCAReport` with self-validation (`docs/architecture.md:227-241`). Hook: POST report to Go Hub (`report:rca:*` in BadgerDB); read hot-reloadable per-role `config:llm:*` (`LLMConfig`). |
| **ML/RCA Incident Integration, Expanded Settings & Config Audit Trail** | `[PLANNED]` | Statistical Incidents UI (`IncidentsView.tsx`) is `[BUILT]` (including root-cause clustering). Remaining: add `AnomalyEvent`, `RCAReport`, and `LLMConfig` types/panels + `GET /api/v1/anomalies`, `GET /api/v1/rca-reports`, annotate/re-run routes; add `config:{detection,llm,forecaster,gateway,retention}:*` tabs & `AuditRecord` versioning/rollback (`docs/architecture.md:258-295`). |
| **In-Cluster Deployment & CI** | `[PLANNED]` | Add backend `Dockerfile`, Python service Dockerfiles, app Helm chart / K8s Deployment+Service+Secret+RBAC (granting `events`, `pods`, `services`, `nodes`, `persistentvolumeclaims`, `namespaces`, `deployments`, `replicasets` read plus `/version`), optional PVCs for Prometheus/Tempo (`emptyDir` today), and CI workflow (`go test ./...`, `go vet ./...`, frontend `npm test`, `tsc -b`, `oxlint`, `vite build`). |
| **Hybrid OTel SDK + eBPF Tracing (Generic & UI-Driven)** | `[PLANNED]` | **Decided:** Keep cluster config 100% app-agnostic (zero hardcoded app/demo overrides). eBPF (OBI) remains the universal zero-touch baseline (`k8s_namespace: "*"` excluding system namespaces) for RED metrics, flows, and fallback spans, complemented by passive OTLP ingest (`:4317/:4318`) for any SDK-instrumented service. **Rules & UI workflow:** (1) `obi-configmap.yaml` uses one generic selector rule (`k8s_pod_labels: {kubevision.io/tracing: "sdk"}` → `exports: ["metrics"]`) so OBI keeps emitting RED metrics while dropping duplicate spans for SDK-owned pods; (2) SDKs set `OTEL_METRICS_EXPORTER=none`; (3) Services / `NodeDetailPanel` surface **Telemetry Source (`OTel SDK` vs `eBPF`)** per service and offer a **Deep Tracing (OTel SDK)** control — if the OTel Operator is installed, patching the selected workload's `instrumentation.opentelemetry.io/inject-<detected-lang>` annotation, `kubevision.io/tracing: "sdk"` label, `OTEL_SERVICE_NAME`, and namespace `Instrumentation` CR (`OTEL_METRICS_EXPORTER=none`), or providing a copyable OTLP snippet otherwise; (4) `tempo/client.go` normalizes language-specific SDK span names (Node `grpc.*`, Python leading `/`) and tags every span with `telemetrySource` (`otel-sdk` vs `ebpf`) alongside `ParentInferred`/`RPCNameInferred` in `TraceWaterfall.tsx`. |
| **Aggregate Trace Analysis (Trace Heatmap, Error Grouping & Slow-Tail Diff)** | `[PARTIAL]` | Service-level RED charts, latency heatmap, deployment rollout markers, and URL/deep-link filters are `[BUILT]`. Still missing in `TracesView.tsx`: trace-list time-bucketed latency & error heatmaps, automated grouping of top error reasons per endpoint across failing traces, and slow-tail vs. baseline trace attribute/span diffing (leveraging stored per-endpoint baselines in `baseliner.go`). |
| **Per-Service Threshold Overrides** | `[PLANNED]` | Allow per-service overrides of global RED and resource-saturation thresholds (`warning` / `critical`) from `SettingsView.tsx` and `NodeDetailPanel.tsx`, persisted in BadgerDB (`config:detection:overrides:<ns>:<svc>`) and evaluated by `detector.go` + UI status indicators. |
| **Agent-Ready MCP Endpoint (`/mcp`)** | `[PLANNED]` | Expose KubeVision's topology, active/resolved incidents, per-endpoint baselines, trace error summaries/outliers, single traces, and PromQL/Loki/K8s evidence queries as read-only Model Context Protocol (MCP) tools so external agents can triage clusters directly without screen-scraping. |

---

## 5. Doc vs. Code Conflicts & Tech Debt

### 5.1 Documentation vs. Code Conflicts

1. **Roadmap Written in Present Tense (`PRD.md`, `README.md`, `docs/architecture.md`):**
   - `README.md:3-4` ("→ ML anomaly detection → Go hub") describes an unbuilt ML pipeline alongside shipped components; the deployment section (`README.md:43-52`) now speaks in "should configure" terms and is accurate on env/token/CORS, though its RBAC list is incomplete (item 4).
   - `PRD.md:22-82` and `docs/architecture.md:5,169-242` describe Python ML, Prophet, `internal/gateway`, Redis/KEDA, LangGraph agents, and hot-reloadable `config:*` namespaces in present tense; none exist in the codebase (`docs/architecture.md:219,247,249,250` and `IncidentsView.tsx` acknowledge they are planned).
2. **Alerting Gap (`deploy/helm/prometheus-values.yaml`):**
   - `alertmanager.enabled: false` carries the comment `# KubeVision handles alerting (gateway module)`, but no gateway or alerting engine exists.
3. **Collector Naming & Hybrid Tracing Contradictions:**
   - `PRD.md:29,72` and `../kubevision-extra/diagrams_mermaid.md:206,217,254,286` still reference "Grafana Beyla" and `BEYLA_*` / `SDK spans`, whereas `deploy/k8s/collection/obi-daemonset.yaml` runs `otel/ebpf-instrument:v1.0.0` (OBI) with `OTEL_EBPF_*` and zero SDKs.
   - `docs/architecture.md:9` states hybrid OTel SDK tracing is planned while `docs/architecture.md:101,303,318` states KubeVision never carries an SDK.
4. **RBAC Documentation Incomplete (`README.md:47-49`, `scripts/README.md:130-132`):**
   - Docs mention only `get`, `list`, and `watch` on core `events`, omitting that the backend reads `nodes`, `namespaces`, `pods`, `services`, `persistentvolumeclaims`, `deployments`, `replicasets`, and discovery `/version` (`k8s/client.go`, `k8s/inventory.go`).
5. **Config UI & Badger Key Space Overstatement (`docs/architecture.md:258-295`):**
   - Docs list 6 `config:*` prefixes (`detection`, `llm`, `retention`, `forecaster`, `gateway`, `ui`) and versioned `AuditRecord` rollback; code only implements `config:ui_settings` (`handlers_config.go`).
6. **Default Namespace Drift (`scripts/README.md:117-120`):**
   - Runbook says `OBSERVED_NAMESPACE` defaults to `boutique`; the binary default is now `default` (`models/config.go`), while the dev scripts still export `boutique` for the demo app.
7. **Gitignored Design Docs (`.gitignore:34`):**
   - `docs/` (containing `docs/architecture.md`) is gitignored while tracked files (`deploy/helm/prometheus-values.yaml`) cite `docs/architecture.md`.

### 5.2 Existing Tech Debt & Fragile Areas (Verified in Current Code)

- **Backend Security, Caching & Fan-Out:**
  - All 16 `GET` routes are unauthenticated even when `KUBEVISION_MODE=production` binds `0.0.0.0` (`routes.go`, deferred by decision in §6).
  - `GET /events` applies `start`/`end` filtering after the limit-bounded index read (`handlers_cluster.go`), so a time-filtered query can miss older in-range events if the newest `limit` events fall outside the range.
  - `tempo.SearchTracesWithOptions` oversamples `max(limit*6, 120)` candidates and enriches up to 80 uncached traces per search (`tempo/client.go`), bounded by a 2s enrichment budget.
  - `HTTP` server (`main.go`) sets `ReadTimeout 15s`, `WriteTimeout 45s`, `IdleTimeout 60s` but no `ReadHeaderTimeout` or `MaxHeaderBytes`; downstream HTTP clients use a `30s` timeout.
  - `GET /health` performs live Prometheus + Loki + Tempo + K8s probes on every call (5s budget) with no caching; concurrent scrapes multiply upstream probes.
- **Backend Correctness:**
  - Remaining `400` responses echo internal error text from `ShouldBindJSON`, `validateThresholds`, `parseTraceWindow`, and `ResolveLogVolumeStep` (`handlers_config.go`, `handlers_traces.go`); currently input-derived messages only, but not centralized like 5xx responses.
- **Frontend Bugs & Debt:**
  - **Inert Theme:** `UISettings.theme` is validated and persisted, but the dashboard is dark-only (`index.html`, `index.css`).
  - **Logs Page Scale:** `LogsView.tsx` renders up to 500 rows via unvirtualized `filteredLogs.map(...)`, and `LogEntryRow` re-parses/re-unwraps JSON on each render.
  - **Traces Datalist Fetch:** `TracesView.tsx` issues a separate `api.getServices` request for the service `<datalist>` on every namespace/window/custom-range change (in addition to trace polling; server-side 5s cache softens it).
  - **Custom Namespace Input:** `Header.tsx` validates DNS-1123 syntax only and still allows namespaces outside `OBSERVED_NAMESPACES`, which trigger `400`s across views when the allowlist is static.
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
