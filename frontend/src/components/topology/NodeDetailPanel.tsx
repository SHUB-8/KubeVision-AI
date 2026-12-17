import React, { useEffect, useRef } from 'react';
import { useApp } from '../../context/useApp';
import { usePolledResource } from '../../hooks/usePolledResource';
import { api } from '../../services/api';
import { Endpoint } from '../../types/api';
import {
  X,
  Server,
  Activity,
  GitBranch,
  Terminal,
  Clock,
  AlertTriangle,
  Globe,
} from 'lucide-react';
import { LoadingSpinner } from '../common/LoadingSpinner';
import { StatusBanner } from '../common/StatusBanner';
import { NodeRedSparklines } from '../services/ServiceRedCharts';
import { formatBytesRate, formatErrorRate, formatMs, formatRate, languageLabel } from '../../lib/format';
import { buildStrictIdentifierRegex } from '../../lib/logs';
import { toEpochSecondsRange } from '../../lib/urlState';
import { DEFAULT_FAILURE_KEYWORD } from '../../lib/logPatterns';
import { resolveThresholds } from '../../lib/thresholds';

interface NodeDetailPanelProps {
  serviceName: string;
  nodeType?: string;
  nodeNamespace?: string;
  directionRole?: 'service' | 'client' | 'egress';
  onClose: () => void;
  /** Runtime language reported by telemetry for this node, when known. */
  language?: string;
  /** Live RED stats of the selected node, for degraded-state actions. */
  stats?: { errorRate?: number; latencyP95?: number; rate?: number; bytesRate?: number };
  /** 'origin' started the cascade, 'inherited' only passed it on. */
  errorRole?: 'origin' | 'inherited';
  /** For an inherited service: the downstream service(s) that failed first. */
  causeName?: string;
  causeNames?: string[];
  failingCallers?: string[];
  /** Verbatim telemetry identifiers pointing to this service (`rpc.service`, `server.address`). */
  targetIdentifiers?: string[];
  onSelectService?: (serviceId: string) => void;
  onFocusCause?: () => void;
}

export const NodeDetailPanel: React.FC<NodeDetailPanelProps> = ({
  serviceName,
  nodeType,
  nodeNamespace,
  directionRole,
  onClose,
  language,
  stats,
  errorRole,
  causeName,
  causeNames,
  failingCallers,
  targetIdentifiers,
  onSelectService,
  onFocusCause,
}) => {
  const {
    activeNamespace,
    timeWindow,
    customRange,
    refreshCount,
    config,
    openLogs,
    openTraces,
    openServiceView,
  } = useApp();
  const drawerRef = useRef<HTMLElement>(null);

  const isExternal = nodeType === 'external' || serviceName.includes('outgoing') || serviceName.startsWith('external:');
  const isCrossNamespace = nodeType === 'cross-namespace';
  const targetNamespace = nodeNamespace || activeNamespace;
  const skipEndpoints = isExternal || isCrossNamespace;

  const { data: endpoints, loading, error } = usePolledResource<Endpoint[]>(
    (signal) =>
      api.getServiceEndpoints(
        serviceName,
        targetNamespace,
        timeWindow,
        signal,
        toEpochSecondsRange(customRange),
      ),
    { initialData: [], deps: [serviceName, targetNamespace, timeWindow, customRange], enabled: !skipEndpoints },
  );

  useEffect(() => {
    const previouslyFocused =
      document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const drawer = drawerRef.current;
    drawer?.focus();

    return () => {
      const active = document.activeElement;
      if (
        previouslyFocused &&
        previouslyFocused.isConnected &&
        (!active || active === document.body || (drawer && drawer.contains(active)))
      ) {
        previouslyFocused.focus();
      }
    };
  }, []);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [onClose]);

  const goToTraces = () => openTraces({ service: serviceName });

  // Degraded-state actions: jump straight to the evidence instead of making
  // the user re-type filters. Thresholds match the row coloring used across
  // the app (>1% errors, >500ms p95).
  const { latencyWarning: latencyWarningThreshold } = resolveThresholds(config?.thresholds);
  const showProtocolStats = config?.display.showProtocolStats ?? true;
  const hasErrors = (stats?.errorRate ?? 0) > 0;
  const isSlow = (stats?.latencyP95 ?? 0) > latencyWarningThreshold;
  const isDegraded = hasErrors || isSlow;
  const goToFailingTraces = () => openTraces({ service: serviceName, status: 'error' });
  const goWithErrorLogs = () =>
    openLogs({
      service: serviceName,
      keyword: DEFAULT_FAILURE_KEYWORD,
      callerPivot: true,
      callerIdentifiers: targetIdentifiers,
    });
  const goWithCallerLogs = (caller: string) => {
    const strictIds = [serviceName, ...(targetIdentifiers ?? [])];
    openLogs({
      service: caller,
      pod: caller,
      keyword: buildStrictIdentifierRegex(strictIds) || DEFAULT_FAILURE_KEYWORD,
      callerPivot: true,
      callerIdentifiers: strictIds,
    });
  };
  const goWithSlowTraces = () => {
    const p95Ms = (stats?.latencyP95 ?? 0) * 1000;
    const threshold = p95Ms > 100 ? Math.round(p95Ms * 0.5) : 100;
    openTraces({ service: serviceName, minDurationMs: threshold });
  };

  const goToLogs = () => openLogs({ service: serviceName });
  const goToServices = () => openServiceView(serviceName);

  return (
    <aside
      ref={drawerRef}
      tabIndex={-1}
      aria-label={`Service details for ${serviceName}`}
      className="kv-drawer-right absolute top-4 right-4 bottom-4 w-96 max-w-[calc(100vw-2rem)] bg-slate-900/95 border border-slate-700/80 rounded-md flex flex-col z-30 overflow-hidden focus:outline-none"
    >
      {/* Header */}
      <div className="p-4 border-b border-slate-800 flex items-center justify-between bg-slate-800/40">
        <div className="flex items-center gap-2.5 overflow-hidden">
          <div className="p-2 rounded-md bg-cyan-500/10 border border-cyan-500/20 text-cyan-400">
            {isExternal ? <Globe className="w-4 h-4" /> : <Server className="w-4 h-4" />}
          </div>
          <div>
            <h3 className="text-sm font-bold text-slate-100 truncate" title={serviceName}>
              {isExternal && serviceName === 'outgoing' ? 'outgoing (egress)' : serviceName}
            </h3>
            <p className="text-[11px] font-mono text-slate-400">
              {isExternal ? 'type: external dependency' : `ns: ${targetNamespace}`}
              {language && (
                <span
                  title={`Runtime language reported by telemetry: ${language}`}
                  className="ml-1.5 px-1 py-px rounded-sm bg-slate-800 border border-slate-700 text-[10px] text-slate-300"
                >
                  {languageLabel(language)}
                </span>
              )}
            </p>
          </div>
        </div>
        <button
          type="button"
          onClick={onClose}
          aria-label="Close service panel"
          className="btn-press min-w-[24px] min-h-[24px] p-1.5 text-slate-400 hover:text-slate-200 rounded-md hover:bg-slate-800"
        >
          <X className="w-4 h-4" />
        </button>
      </div>

      {/* Action Shortcut Bar — only shown for services inside the active namespace */}
      {!skipEndpoints && (
        <div className="grid grid-cols-3 gap-1 p-2 bg-slate-950/40 border-b border-slate-800/80 text-[11px] font-medium">
          <button
            type="button"
            onClick={goToServices}
            aria-label={`Metrics for ${serviceName}`}
            className="btn-press min-h-[24px] flex items-center justify-center gap-1.5 py-1.5 px-2 rounded-md bg-slate-800/70 hover:bg-cyan-500/15 text-slate-300 hover:text-cyan-300 border border-slate-700/50"
          >
            <Activity className="w-3 h-3 text-cyan-400" />
            <span>Metrics</span>
          </button>
          <button
            type="button"
            onClick={goToTraces}
            aria-label={`Traces for ${serviceName}`}
            className="btn-press min-h-[24px] flex items-center justify-center gap-1.5 py-1.5 px-2 rounded-md bg-slate-800/70 hover:bg-cyan-500/15 text-slate-300 hover:text-cyan-300 border border-slate-700/50"
          >
            <GitBranch className="w-3 h-3 text-cyan-400" />
            <span>Traces</span>
          </button>
          <button
            type="button"
            onClick={goToLogs}
            aria-label={`Logs for ${serviceName}`}
            className="btn-press min-h-[24px] flex items-center justify-center gap-1.5 py-1.5 px-2 rounded-md bg-slate-800/70 hover:bg-cyan-500/15 text-slate-300 hover:text-cyan-300 border border-slate-700/50"
          >
            <Terminal className="w-3 h-3 text-cyan-400" />
            <span>Logs</span>
          </button>
        </div>
      )}

      {/* Live Telemetry Summary */}
      <div className="grid grid-cols-3 gap-2 px-3 py-2 bg-slate-950/40 border-b border-slate-800 text-[10px] font-mono tabular-nums">
        <div>
          <span className="text-slate-400 uppercase block tracking-wider text-[9px]">
            {directionRole === 'egress'
              ? 'Egress'
              : directionRole === 'client'
                ? 'Outbound'
                : 'Inbound'}
          </span>
          <span className="text-slate-200 font-medium">
            {stats?.rate ? `${stats.rate.toFixed(1)}/s` : '—'}
          </span>
        </div>
        <div>
          <span className="text-slate-400 uppercase block tracking-wider text-[9px]">P95 Latency</span>
          <span className={`font-medium ${isSlow ? 'text-amber-400' : 'text-slate-200'}`}>
            {stats?.latencyP95 ? `${(stats.latencyP95 * 1000).toFixed(1)} ms` : '—'}
          </span>
        </div>
        <div>
          <span className="text-slate-400 uppercase block tracking-wider text-[9px]">Throughput</span>
          <span className="text-cyan-300 font-medium">
            {stats?.bytesRate ? formatBytesRate(stats.bytesRate) : '—'}
          </span>
        </div>
      </div>

      {/* Degraded strip: only when the node is actually failing or slow */}
      {isDegraded && (
        <div
          className={`mx-3 mt-3 rounded-md border p-2.5 text-xs space-y-2 ${
            hasErrors
              ? 'border-rose-500/40 bg-rose-500/10 text-rose-200'
              : 'border-amber-500/40 bg-amber-500/10 text-amber-200'
          }`}
        >
          <div className="flex items-center gap-1.5 font-semibold">
            <AlertTriangle className="w-3.5 h-3.5" />
            <span>
              {hasErrors && isSlow
                ? `Degraded: ${formatErrorRate(stats?.errorRate)} errors, p95 ${((stats?.latencyP95 ?? 0) * 1000).toFixed(0)} ms`
                : hasErrors
                ? `Failing: ${formatErrorRate(stats?.errorRate)} errors`
                : `Slow: p95 ${((stats?.latencyP95 ?? 0) * 1000).toFixed(0)} ms`}
            </span>
          </div>
          {hasErrors && errorRole === 'inherited' && (causeNames?.length || causeName) && (
            <p className="text-[11px] leading-relaxed text-rose-200/90">
              Its own calls are failing downstream in{' '}
              <span className="font-semibold text-rose-200">
                {(causeNames?.length ? causeNames : [causeName!]).join(', ')}
              </span>{' '}
              — start there, not with this service's logs.
            </p>
          )}
          {hasErrors && errorRole === 'origin' && (
            <p className="text-[11px] leading-relaxed text-rose-200/90">
              This is where the failure starts: its own calls fail while its callers stay clean.
            </p>
          )}
          <div className="flex flex-wrap gap-1.5">
            {hasErrors && (
              <>
                <button
                  onClick={goToFailingTraces}
                  className="btn-press flex-1 min-w-[105px] flex items-center justify-center gap-1 py-1.5 px-2 rounded-md bg-rose-500/15 hover:bg-rose-500/25 border border-rose-500/40 text-rose-200"
                  title="Open Tempo traces filtered to failing spans (server-side)"
                >
                  <GitBranch className="w-3 h-3 shrink-0" />
                  <span>Failing traces</span>
                </button>
                {errorRole === 'inherited' &&
                  (causeNames?.length ? causeNames : causeName ? [causeName] : []).map((target) => (
                    <button
                      key={target}
                      onClick={() => (onSelectService ? onSelectService(target) : onFocusCause?.())}
                      className="btn-press flex-1 min-w-[105px] flex items-center justify-center gap-1 py-1.5 px-2 rounded-md bg-slate-800/70 hover:bg-slate-700 border border-slate-700 text-slate-200"
                      title={`Inspect ${target}, the failing downstream dependency`}
                    >
                      <AlertTriangle className="w-3 h-3 text-rose-400 shrink-0" />
                      <span className="truncate">Cause: {target}</span>
                    </button>
                  ))}
                <button
                  onClick={goWithErrorLogs}
                  className="btn-press flex-1 min-w-[105px] flex items-center justify-center gap-1 py-1.5 px-2 rounded-md bg-rose-500/15 hover:bg-rose-500/25 border border-rose-500/40 text-rose-200"
                  title="Open Loki logs filtered to error/timeout lines"
                >
                  <Terminal className="w-3 h-3 shrink-0" />
                  <span>Error logs</span>
                </button>
                {failingCallers && failingCallers.length > 0 && (
                  <button
                    onClick={() => goWithCallerLogs(failingCallers[0])}
                    className="btn-press flex-1 min-w-[125px] flex items-center justify-center gap-1 py-1.5 px-2 rounded-md bg-amber-500/15 hover:bg-amber-500/25 border border-amber-500/40 text-amber-200"
                    title={`Open ${failingCallers[0]} caller logs (client-side timeouts and connection errors are often logged by the caller)`}
                  >
                    <Terminal className="w-3 h-3 shrink-0" />
                    <span className="truncate">Caller: {failingCallers[0]}</span>
                  </button>
                )}
              </>
            )}
            {isSlow && (
              <button
                onClick={goWithSlowTraces}
                className="btn-press flex-1 min-w-[105px] flex items-center justify-center gap-1 py-1.5 px-2 rounded-md bg-amber-500/15 hover:bg-amber-500/25 border border-amber-500/40 text-amber-200"
                title="Open Tempo traces filtered to slow requests (≥ 100 ms)"
              >
                <Clock className="w-3 h-3 shrink-0" />
                <span>Slow traces</span>
              </button>
            )}
          </div>
        </div>
      )}

      {/* Content */}
      <div className="flex-1 overflow-y-auto p-4 space-y-4">
        {isCrossNamespace ? (
          <div className="p-3.5 bg-slate-800/40 border border-slate-700/60 rounded-md text-xs font-mono space-y-2">
            <div className="flex items-center gap-2 text-cyan-300 font-semibold">
              <Server className="w-4 h-4 text-cyan-400" />
              <span>Cross-Namespace Dependency</span>
            </div>
            <p className="text-slate-300 text-[11px] leading-relaxed">
              This workload runs in namespace <code className="text-cyan-300">{targetNamespace}</code>, outside the currently selected <code className="text-slate-200">{activeNamespace}</code> view.
            </p>
          </div>
        ) : isExternal ? (
          <div className="p-3.5 bg-slate-800/40 border border-slate-700/60 rounded-md text-xs font-mono space-y-2">
            <div className="flex items-center gap-2 text-cyan-300 font-semibold">
              <Globe className="w-4 h-4 text-cyan-400" />
              <span>External Egress Traffic</span>
            </div>
            <p className="text-slate-300 text-[11px] leading-relaxed">
              Aggregated outbound network calls from workloads in this namespace to destinations that did not resolve to an internal Kubernetes service.
            </p>
            <p className="text-[10px] text-slate-400 leading-relaxed">
              Server-side endpoint metrics and latency histograms are not instrumented on external hosts.
            </p>
          </div>
        ) : (
          <div className="space-y-4">
            <NodeRedSparklines
              serviceName={serviceName}
              namespace={targetNamespace}
              timeWindow={timeWindow}
              customRange={customRange}
              refreshCount={refreshCount}
              fallbackErrorRate={stats?.errorRate}
            />
            <div>
            <div className="flex items-center justify-between mb-2">
              <h4 className="text-xs font-semibold uppercase tracking-wider text-slate-400">
                Live Endpoints ({endpoints.length})
              </h4>
              <span className="text-[10px] font-mono text-slate-400">
                {customRange ? 'custom range' : timeWindow}
              </span>
            </div>

            {loading ? (
              <LoadingSpinner message="Loading endpoints…" size="sm" />
            ) : error ? (
              <StatusBanner
                variant="error"
                className="p-3 rounded-md bg-rose-500/10 border border-rose-500/20 text-rose-300 text-xs"
              >
                {error}
              </StatusBanner>
            ) : endpoints.length === 0 ? (
              <p className="text-xs text-slate-400 italic py-2">
                {directionRole === 'client'
                  ? 'This workload generates outbound traffic and exposes no inbound endpoints.'
                  : 'No HTTP/gRPC endpoints recorded in this window.'}
              </p>
            ) : (
              <div className="space-y-2">
                {endpoints.map((ep, idx) => (
                  <div
                    key={idx}
                    className="p-2.5 rounded-md bg-slate-800/50 border border-slate-700/60 hover:border-slate-600 transition"
                  >
                    <div className="flex items-center justify-between gap-1 mb-1.5">
                      <span className="text-[11px] font-mono font-medium text-cyan-300 break-all">
                        {ep.path}
                      </span>
                      {showProtocolStats && ep.method && (
                        <span className="text-[9px] px-1 py-0.5 font-mono uppercase bg-slate-700 text-slate-300 rounded font-semibold shrink-0">
                          {ep.method}
                        </span>
                      )}
                    </div>

                    <div className="grid grid-cols-3 gap-1 pt-1.5 border-t border-slate-700/40 text-[10px] font-mono">
                      <div>
                        <span className="text-slate-400 block">Rate</span>
                        <span className="text-slate-200">
                          {ep.rate > 0 ? formatRate(ep.rate) : <span className="text-slate-400">not measured</span>}
                        </span>
                      </div>
                      <div>
                        <span className="text-slate-400 block">P95</span>
                        <span className="text-slate-200">
                          {ep.latencyP95 > 0 ? formatMs(ep.latencyP95 * 1000) : <span className="text-slate-400">not measured</span>}
                        </span>
                      </div>
                      <div>
                        <span className="text-slate-400 block">P99</span>
                        <span className="text-slate-200">
                          {ep.latencyP99 > 0 ? formatMs(ep.latencyP99 * 1000) : <span className="text-slate-400">not measured</span>}
                        </span>
                      </div>
                    </div>
                  </div>
                ))}
              </div>
            )}
            </div>
          </div>
        )}
      </div>
    </aside>
  );
};
