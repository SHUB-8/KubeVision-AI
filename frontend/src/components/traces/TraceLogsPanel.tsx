import React, { useEffect, useId, useMemo, useState } from 'react';
import { X, Terminal, Search, ArrowUpRight } from 'lucide-react';
import { api } from '../../services/api';
import { useApp } from '../../context/useApp';
import { TraceLogs } from '../../types/api';
import { LoadingSpinner } from '../common/LoadingSpinner';
import { ToggleButton } from '../common/ToggleButton';
import { unwrapLogLine, matchesSuspiciousLog } from '../../lib/logs';
import { SUSPICIOUS_LOG_PATTERN } from '../../lib/logPatterns';
import { useDialogFocus } from '../../hooks/useDialogFocus';
import { usePolledResource } from '../../hooks/usePolledResource';

interface TraceLogsPanelProps {
  traceId: string;
  onClose: () => void;
}

/** Nanosecond strings exceed Number precision; keep only the millisecond prefix. */
const nsToMs = (ns: string): number => Number(ns.slice(0, 13));

const formatTime = (ns: string): string => {
  const ms = nsToMs(ns);
  if (!Number.isFinite(ms)) return '—';
  return new Date(ms).toLocaleTimeString();
};

export const TraceLogsPanel: React.FC<TraceLogsPanelProps> = ({ traceId, onClose }) => {
  const { activeNamespace, openLogs } = useApp();
  const dialogRef = useDialogFocus(onClose);
  const titleId = useId();
  const [userFilterChoice, setUserFilterChoice] = useState<{ traceId: string; value: boolean } | null>(null);
  const [keyword, setKeyword] = useState<string>('');
  const [selectedServices, setSelectedServices] = useState<Set<string>>(() => new Set());

  const { data, loading, error } = usePolledResource<TraceLogs | null>(
    (signal) => api.getTraceLogs(traceId, activeNamespace || undefined, signal),
    { initialData: null, deps: [traceId, activeNamespace] },
  );

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [onClose]);

  const windowSeconds =
    data && data.endNs > data.startNs ? Math.round((data.endNs - data.startNs) / 1_000_000_000) : 0;

  const entries = data?.entries ?? [];
  const suspiciousCount = entries.filter((entry) => matchesSuspiciousLog(entry.line, SUSPICIOUS_LOG_PATTERN)).length;
  const defaultOnlySuspicious = !(suspiciousCount === 0 && entries.length > 0);
  const onlySuspicious = userFilterChoice?.traceId === traceId ? userFilterChoice.value : defaultOnlySuspicious;
  const setOnlySuspicious = (value: boolean) => setUserFilterChoice({ traceId, value });
  const visibleEntries = useMemo(() => {
    const kw = keyword.trim().toLowerCase();
    return entries.filter((entry) => {
      if (onlySuspicious && !matchesSuspiciousLog(entry.line, SUSPICIOUS_LOG_PATTERN)) {
        return false;
      }
      if (selectedServices.size > 0) {
        const svc = entry.service || entry.labels?.kubernetes_pod_name || '';
        if (!selectedServices.has(svc)) return false;
      }
      if (kw) {
        const unwrapped = unwrapLogLine(entry.line);
        const hay = `${unwrapped.message} ${unwrapped.errorDetail ?? ''} ${entry.line}`.toLowerCase();
        if (!hay.includes(kw)) return false;
      }
      return true;
    });
  }, [entries, onlySuspicious, selectedServices, keyword]);

  const toggleServiceChip = (service: string) => {
    setSelectedServices((prev) => {
      const next = new Set(prev);
      if (next.has(service)) next.delete(service);
      else next.add(service);
      return next;
    });
  };

  const handleOpenInLogs = () => {
    const targetSvc = selectedServices.size === 1 ? Array.from(selectedServices)[0] : null;
    openLogs({
      service: targetSvc,
      pod: targetSvc ?? undefined,
      keyword: keyword.trim() || undefined,
      fromNs: data?.startNs,
      toNs: data?.endNs,
      label: 'trace window',
      callerPivot: Boolean(targetSvc),
      callerIdentifiers: [traceId],
    });
    onClose();
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/70 p-4"
      onClick={onClose}
      role="dialog"
      aria-modal="true"
      aria-labelledby={titleId}
    >
      <div
        ref={dialogRef}
        tabIndex={-1}
        className="w-full max-w-4xl max-h-[80vh] flex flex-col rounded-md border border-slate-700 bg-slate-900 shadow-xl focus:outline-none"
        onClick={(event) => event.stopPropagation()}
      >
        <div className="flex items-start justify-between gap-3 p-4 border-b border-slate-800">
          <div className="min-w-0">
            <h3 id={titleId} className="flex items-center gap-2 text-sm font-bold text-slate-100">
              <Terminal className="w-4 h-4 text-emerald-400" />
              Logs around this trace
            </h3>
            <p className="mt-1 text-[11px] font-mono text-slate-400 truncate">
              every service in the trace · {windowSeconds}s window · {data?.entries.length ?? 0} lines
              {data?.truncated ? ` (capped at ${data.limit ?? data.entries.length})` : ''}
            </p>
            {data?.truncated && (
              <p className="mt-1 text-[11px] font-mono text-amber-300" role="status">
                Truncated to the first {data.limit ?? data.entries.length} lines in chronological order.
              </p>
            )}
            {data && data.entries.length > 0 && (
              <div className="mt-2 flex flex-wrap items-center gap-2" role="group" aria-label="Filter trace log lines">
                <button
                  type="button"
                  aria-pressed={onlySuspicious}
                  onClick={() => setOnlySuspicious(true)}
                  className={`px-2 py-0.5 min-h-[24px] rounded border text-[10px] font-mono transition cursor-pointer ${
                    onlySuspicious
                      ? 'bg-rose-500/15 border-rose-500/40 text-rose-300'
                      : 'bg-slate-800 border-slate-700 text-slate-400 hover:text-slate-200'
                  }`}
                  title="Lines that look like an error or a stack trace"
                >
                  suspicious {suspiciousCount}
                </button>
                <button
                  type="button"
                  aria-pressed={!onlySuspicious}
                  onClick={() => setOnlySuspicious(false)}
                  className={`px-2 py-0.5 min-h-[24px] rounded border text-[10px] font-mono transition cursor-pointer ${
                    !onlySuspicious
                      ? 'bg-slate-700 border-slate-600 text-slate-200'
                      : 'bg-slate-800 border-slate-700 text-slate-400 hover:text-slate-200'
                  }`}
                  title="Every line emitted by these services in the window"
                >
                  all {data.entries.length}
                </button>
                <div className="relative">
                  <Search className="w-3 h-3 absolute left-2 top-1/2 -translate-y-1/2 text-slate-400" aria-hidden="true" />
                  <input
                    type="text"
                    value={keyword}
                    onChange={(e) => setKeyword(e.target.value)}
                    placeholder="Filter lines..."
                    aria-label="Filter trace log lines by keyword"
                    className="h-6 pl-6 pr-2 rounded border border-slate-700 bg-slate-950 text-[11px] font-mono text-slate-200 placeholder:text-slate-500 focus:border-cyan-500"
                  />
                </div>
                <button
                  type="button"
                  onClick={handleOpenInLogs}
                  className="min-h-6 inline-flex items-center gap-1 rounded border border-cyan-500/40 bg-cyan-500/10 px-2 text-[10px] font-mono text-cyan-200 hover:bg-cyan-500/20 cursor-pointer"
                >
                  <span>Open in Logs</span>
                  <ArrowUpRight className="w-3 h-3" aria-hidden="true" />
                </button>
              </div>
            )}
            {data && data.services.length > 0 && (
              <div className="mt-2 flex flex-wrap gap-1" role="group" aria-label="Filter by trace service">
                {data.services.map((service) => {
                  const active = selectedServices.has(service);
                  return (
                    <ToggleButton
                      key={service}
                      pressed={active}
                      onClick={() => toggleServiceChip(service)}
                      className={`px-1.5 py-0.5 rounded border text-[10px] font-mono transition cursor-pointer ${
                        active
                          ? 'bg-cyan-500/20 border-cyan-500/50 text-cyan-200'
                          : 'bg-slate-800 border-slate-700 text-slate-300 hover:border-slate-500'
                      }`}
                    >
                      {service}
                    </ToggleButton>
                  );
                })}
                {selectedServices.size > 0 && (
                  <button
                    type="button"
                    onClick={() => setSelectedServices(new Set())}
                    className="px-1.5 py-0.5 text-[10px] font-mono text-cyan-300 hover:text-cyan-200 cursor-pointer"
                  >
                    clear services
                  </button>
                )}
              </div>
            )}
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="Close related logs"
            className="min-w-[24px] min-h-[24px] p-1.5 rounded-md text-slate-400 hover:text-slate-200 hover:bg-slate-800 transition shrink-0"
            title="Close"
          >
            <X className="w-4 h-4" />
          </button>
        </div>

        <div className="flex-1 overflow-y-auto divide-y divide-slate-800/60 font-mono text-[11px]">
          {loading ? (
            <div className="h-40 flex items-center justify-center">
              <LoadingSpinner message="Loading logs for every service…" size="sm" />
            </div>
          ) : error ? (
            <div className="p-6 text-rose-300 text-xs">Failed to load logs: {error}</div>
          ) : !data || data.entries.length === 0 ? (
            <div className="p-6 space-y-1 text-xs text-slate-400">
              <p className="text-slate-300 font-semibold">No log line was emitted by any service in this window.</p>
              <p>
                That is normal: a failure can exist only as a span status. The failing span's
                status message (shown in the trace) is often the only recorded explanation.
              </p>
            </div>
          ) : visibleEntries.length === 0 ? (
            <div className="p-6 space-y-1 text-xs text-slate-400">
              <p className="text-slate-300 font-semibold">No suspicious line in this window.</p>
              <p>Switch to “all” to read everything the trace's services logged around it.</p>
            </div>
          ) : (
            visibleEntries.map((entry, index) => {
              const unwrapped = unwrapLogLine(entry.line);
              return (
                <div key={index} className="flex gap-3 px-3 py-1.5 hover:bg-slate-800/40">
                  <span className="shrink-0 text-slate-400">{formatTime(entry.timestamp)}</span>
                  <span className="shrink-0 w-32 truncate text-cyan-300" title={entry.service}>
                    {entry.service || entry.labels?.kubernetes_pod_name || 'unknown'}
                  </span>
                  <span className="min-w-0 whitespace-pre-wrap break-words text-slate-200">
                    <span>{unwrapped.message}</span>
                    {unwrapped.errorDetail && (
                      <span className="ml-2 text-rose-300">{unwrapped.errorDetail}</span>
                    )}
                  </span>
                </div>
              );
            })
          )}
        </div>

        <div className="px-4 py-2 border-t border-slate-800 text-[10px] text-slate-400">
          Logs are timestamped on receipt, so the window is padded ±seconds around the trace.
        </div>
      </div>
    </div>
  );
};
