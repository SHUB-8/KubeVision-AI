import React, { useEffect, useRef } from 'react';
import {
  Activity,
  AlertTriangle,
  ArrowRight,
  Clock,
  GitBranch,
  Terminal,
  X,
} from 'lucide-react';
import { useApp } from '../../context/useApp';
import { MetricSource } from '../../types/api';
import { formatBytesRate, formatErrorRate, formatMs, formatRate } from '../../lib/format';
import { buildStrictIdentifierRegex } from '../../lib/logs';
import { DEFAULT_FAILURE_KEYWORD } from '../../lib/logPatterns';
import { resolveThresholds } from '../../lib/thresholds';
import { StatusBanner } from '../common/StatusBanner';

export interface EdgeDetailData {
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

interface EdgeDetailPanelProps {
  edge: EdgeDetailData;
  onClose: () => void;
  onSelectService: (serviceId: string) => void;
}

export const EdgeDetailPanel: React.FC<EdgeDetailPanelProps> = ({
  edge,
  onClose,
  onSelectService,
}) => {
  const { config, openTraces, openLogs } = useApp();
  const drawerRef = useRef<HTMLElement>(null);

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

  const { errorRateWarning, latencyWarning } = resolveThresholds(config?.thresholds);
  const hasErrors = (edge.errorRate ?? 0) > errorRateWarning;
  const hasLatencyWarn = (edge.latencyP95 ?? 0) > latencyWarning;
  const slowMsThreshold = Math.round(latencyWarning * 1000);

  return (
    <aside
      ref={drawerRef}
      tabIndex={-1}
      aria-label={`Edge details: ${edge.source} to ${edge.target}`}
      className="fixed top-14 right-4 bottom-4 z-30 w-96 max-w-[calc(100vw-2rem)] rounded-lg border border-[var(--color-border-strong)] bg-slate-900/95 backdrop-blur-md shadow-2xl flex flex-col overflow-hidden focus:outline-none"
    >
      {/* Header */}
      <div className="flex items-start justify-between gap-2 px-4 py-3.5 border-b border-slate-800 bg-slate-950/60">
        <div className="min-w-0 space-y-1.5">
          <div className="flex items-center gap-1.5 text-[10px] font-mono uppercase tracking-wider text-slate-400">
            <span>Service Link</span>
            {edge.protocol && (
              <span className="px-1.5 py-0.5 rounded bg-cyan-500/15 border border-cyan-500/30 text-cyan-300 font-semibold">
                {edge.protocol}
              </span>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-1.5 text-sm font-mono font-semibold">
            <button
              type="button"
              onClick={() => onSelectService(edge.source)}
              className="truncate max-w-[140px] px-1.5 py-0.5 rounded bg-slate-800 hover:bg-slate-700 text-cyan-300 hover:text-cyan-200 border border-slate-700 cursor-pointer"
              title={`Inspect caller ${edge.source}`}
            >
              {edge.source}
            </button>
            <ArrowRight className="w-3.5 h-3.5 text-slate-500 shrink-0" aria-hidden="true" />
            <button
              type="button"
              onClick={() => onSelectService(edge.target)}
              className="truncate max-w-[140px] px-1.5 py-0.5 rounded bg-slate-800 hover:bg-slate-700 text-cyan-300 hover:text-cyan-200 border border-slate-700 cursor-pointer"
              title={`Inspect callee ${edge.target}`}
            >
              {edge.target}
            </button>
          </div>
        </div>
        <button
          type="button"
          onClick={onClose}
          aria-label="Close edge inspector"
          className="min-w-[24px] min-h-[24px] p-1.5 rounded-md text-slate-400 hover:text-slate-100 hover:bg-slate-800 transition shrink-0 cursor-pointer"
        >
          <X className="w-4 h-4" />
        </button>
      </div>

      {/* Body */}
      <div className="flex-1 overflow-y-auto p-4 space-y-4">
        {hasErrors && (
          <StatusBanner variant="error" className="px-3 py-2 text-[11px] font-mono">
            Error rate {formatErrorRate(edge.errorRate)} exceeds the {formatErrorRate(errorRateWarning)} threshold on this link.
          </StatusBanner>
        )}

        {/* Link RED Metrics */}
        <div className="grid grid-cols-2 gap-2.5">
          <div className="p-3 rounded-md bg-slate-950/70 border border-slate-800">
            <div className="flex items-center gap-1.5 text-[10px] font-mono uppercase tracking-wider text-slate-400">
              <Activity className="w-3 h-3 text-cyan-400" aria-hidden="true" />
              <span>Request Rate</span>
            </div>
            <div className="mt-1 text-base font-mono font-bold text-slate-100 tabular-nums">
              {edge.rate !== undefined && edge.rate > 0 ? formatRate(edge.rate) : '—'}
            </div>
            {edge.rateSource === 'estimated' && (
              <div className="mt-0.5 text-[10px] font-mono text-amber-300">
                estimated from peer traffic
              </div>
            )}
          </div>

          <div className="p-3 rounded-md bg-slate-950/70 border border-slate-800">
            <div className="flex items-center gap-1.5 text-[10px] font-mono uppercase tracking-wider text-slate-400">
              <AlertTriangle className="w-3 h-3 text-rose-400" aria-hidden="true" />
              <span>Error Rate</span>
            </div>
            <div
              className={`mt-1 text-base font-mono font-bold tabular-nums ${
                hasErrors ? 'text-rose-400' : (edge.errorRate ?? 0) > 0 ? 'text-amber-300' : 'text-emerald-400'
              }`}
            >
              {edge.errorRate !== undefined ? formatErrorRate(edge.errorRate) : '0.0%'}
            </div>
          </div>

          <div className="p-3 rounded-md bg-slate-950/70 border border-slate-800">
            <div className="flex items-center gap-1.5 text-[10px] font-mono uppercase tracking-wider text-slate-400">
              <Clock className="w-3 h-3 text-amber-400" aria-hidden="true" />
              <span>P95 Latency</span>
            </div>
            <div
              className={`mt-1 text-base font-mono font-bold tabular-nums ${
                hasLatencyWarn ? 'text-amber-300' : 'text-slate-100'
              }`}
            >
              {edge.latencyP95 !== undefined && edge.latencyP95 > 0
                ? formatMs(edge.latencyP95 * 1000)
                : '—'}
            </div>
            {edge.latencySource === 'traces' && (
              <div className="mt-0.5 text-[10px] font-mono text-amber-300">
                sampled from traces
              </div>
            )}
          </div>

          <div className="p-3 rounded-md bg-slate-950/70 border border-slate-800">
            <div className="text-[10px] font-mono uppercase tracking-wider text-slate-400">
              Throughput
            </div>
            <div className="mt-1 text-base font-mono font-bold text-slate-100 tabular-nums">
              {edge.bytesRate !== undefined && edge.bytesRate > 0
                ? formatBytesRate(edge.bytesRate)
                : '—'}
            </div>
          </div>
        </div>

        {/* Drilldown Shortcuts */}
        <div className="space-y-2">
          <div className="text-[10px] font-mono uppercase tracking-wider text-slate-400">
            Investigate This Hop
          </div>
          <div className="grid grid-cols-2 gap-2">
            <button
              type="button"
              onClick={() =>
                openTraces({
                  service: edge.source,
                  targetService: edge.target,
                  status: 'error',
                })
              }
              className="btn-press flex items-center justify-center gap-1.5 px-2.5 py-2 rounded-md border border-rose-500/40 bg-rose-500/15 text-xs font-mono text-rose-200 hover:bg-rose-500/25 cursor-pointer"
            >
              <AlertTriangle className="w-3.5 h-3.5" aria-hidden="true" />
              <span>Failing traces</span>
            </button>

            <button
              type="button"
              onClick={() =>
                openTraces({
                  service: edge.source,
                  targetService: edge.target,
                })
              }
              className="btn-press flex items-center justify-center gap-1.5 px-2.5 py-2 rounded-md border border-cyan-500/40 bg-cyan-500/15 text-xs font-mono text-cyan-200 hover:bg-cyan-500/25 cursor-pointer"
            >
              <GitBranch className="w-3.5 h-3.5" aria-hidden="true" />
              <span>All edge traces</span>
            </button>

            <button
              type="button"
              onClick={() =>
                openTraces({
                  service: edge.source,
                  targetService: edge.target,
                  minDurationMs: slowMsThreshold,
                })
              }
              className="btn-press flex items-center justify-center gap-1.5 px-2.5 py-2 rounded-md border border-slate-700 bg-slate-800/80 text-xs font-mono text-slate-200 hover:border-amber-500/40 hover:text-amber-200 cursor-pointer"
            >
              <Clock className="w-3.5 h-3.5" aria-hidden="true" />
              <span>Slow traces (≥{slowMsThreshold}ms)</span>
            </button>

            <button
              type="button"
              onClick={() => {
                const strictIds = [
                  edge.target,
                  ...(edge.rpcServices ?? []),
                  ...(edge.serverAddresses ?? []),
                ];
                openLogs({
                  service: edge.source,
                  pod: edge.source,
                  keyword: hasErrors
                    ? buildStrictIdentifierRegex(strictIds) || DEFAULT_FAILURE_KEYWORD
                    : undefined,
                  callerPivot: hasErrors,
                  callerIdentifiers: strictIds,
                });
              }}
              className="btn-press flex items-center justify-center gap-1.5 px-2.5 py-2 rounded-md border border-slate-700 bg-slate-800/80 text-xs font-mono text-slate-200 hover:border-emerald-500/40 hover:text-emerald-200 cursor-pointer"
            >
              <Terminal className="w-3.5 h-3.5" aria-hidden="true" />
              <span>Caller logs</span>
            </button>
          </div>
        </div>
      </div>
    </aside>
  );
};
