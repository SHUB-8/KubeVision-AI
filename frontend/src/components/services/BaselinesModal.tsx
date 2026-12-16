import React, { useState, useEffect, useCallback, useMemo } from 'react';
import { useApp } from '../../context/useApp';
import { useDialogFocus } from '../../hooks/useDialogFocus';
import { api } from '../../services/api';
import { Baseline } from '../../types/api';
import { X, RefreshCw, Database, TrendingUp } from 'lucide-react';
import { LoadingSpinner } from '../common/LoadingSpinner';
import { IconButton } from '../common/IconButton';
import { StatusBanner } from '../common/StatusBanner';
import { formatAge, formatErrorRate, formatMs, formatRate } from '../../lib/format';
import { isMinBucketQuantileFloor } from '../../lib/trace';

interface BaselinesModalProps {
  serviceName: string;
  onClose: () => void;
}

export const BaselinesModal: React.FC<BaselinesModalProps> = ({
  serviceName,
  onClose,
}) => {
  const { activeNamespace, timeWindow, addToast } = useApp();
  const [baselines, setBaselines] = useState<Baseline[]>([]);
  const [loadedKey, setLoadedKey] = useState<string | null>(null);
  const [recalculating, setRecalculating] = useState<boolean>(false);
  const [error, setError] = useState<string | null>(null);
  const currentKey = `${activeNamespace}:${serviceName}:${timeWindow}`;
  const loading = loadedKey !== currentKey;
  const dialogRef = useDialogFocus(onClose);

  const quantilePeers = useMemo(() => {
    const map = new Map<string, { p50?: number; p95?: number }>();
    for (const item of baselines) {
      const ep = item.endpoint || '/';
      let pair = map.get(ep);
      if (!pair) {
        pair = {};
        map.set(ep, pair);
      }
      if (item.metric === 'latency_p50') pair.p50 = item.value;
      else if (item.metric === 'latency_p95') pair.p95 = item.value;
    }
    return map;
  }, [baselines]);

  const fetchBaselines = useCallback(async () => {
    setError(null);
    try {
      const data = await api.getBaselines(serviceName, activeNamespace, timeWindow);
      setBaselines(data);
    } catch (err: any) {
      setError(err.message);
    } finally {
      setLoadedKey(`${activeNamespace}:${serviceName}:${timeWindow}`);
    }
  }, [activeNamespace, serviceName, timeWindow]);

  useEffect(() => {
    let active = true;
    const key = `${activeNamespace}:${serviceName}:${timeWindow}`;
    api.getBaselines(serviceName, activeNamespace, timeWindow)
      .then((data) => {
        if (!active) return;
        setBaselines(data);
        setError(null);
      })
      .catch((err: any) => {
        if (active) setError(err.message);
      })
      .finally(() => {
        if (active) setLoadedKey(key);
      });
    return () => {
      active = false;
    };
  }, [activeNamespace, serviceName, timeWindow]);

  const handleRecalculate = async () => {
    setRecalculating(true);
    try {
      const res = await api.recalculateBaselines(activeNamespace, timeWindow);
      addToast('success', res.message || 'Baselines recalculated successfully in BadgerDB');
      await fetchBaselines();
    } catch (err: any) {
      addToast('error', `Recalculation failed: ${err.message}`);
    } finally {
      setRecalculating(false);
    }
  };

  return (
    <div
      className="kv-backdrop fixed inset-0 z-50 flex items-center justify-center p-4 bg-slate-950/80"
      onClick={onClose}
      role="dialog"
      aria-modal="true"
      aria-labelledby="baselines-modal-title"
    >
      <div
        ref={dialogRef}
        tabIndex={-1}
        className="kv-modal bg-slate-900 border border-slate-700/80 rounded-md w-full max-w-2xl overflow-hidden flex flex-col max-h-[85vh] focus:outline-none"
        onClick={(e) => e.stopPropagation()}
      >
        {/* Modal Header */}
        <div className="p-4 border-b border-slate-800 flex items-center justify-between bg-slate-800/40">
          <div className="flex items-center gap-3">
            <div className="p-2 rounded-md bg-cyan-500/10 border border-cyan-500/20 text-cyan-400">
              <Database className="w-5 h-5" />
            </div>
            <div>
              <h3 id="baselines-modal-title" className="text-sm font-bold text-slate-100 flex items-center gap-2">
                <span>Stored Baselines</span>
                <span className="font-mono text-cyan-400">({serviceName})</span>
              </h3>
              <p className="text-xs text-slate-400 font-mono">
                Prometheus RED snapshots persisted in BadgerDB (7-day retention)
              </p>
            </div>
          </div>
          <IconButton
            onClick={onClose}
            label="Close baselines modal"
            className="text-slate-400 hover:text-slate-200 hover:bg-slate-800 shrink-0"
          >
            <X className="w-5 h-5" aria-hidden="true" />
          </IconButton>
        </div>

        {/* Modal Body */}
        <div className="p-6 overflow-y-auto flex-1 space-y-4">
          <div className="flex items-center justify-between gap-4">
            <span className="text-xs text-slate-400">
              Snapshots of request rate, error rate, and P50/P95/P99 latency (service &amp; per-endpoint) for the {timeWindow} window.
            </span>
            <button
              onClick={handleRecalculate}
              disabled={recalculating}
              className="btn-press flex items-center gap-1.5 px-3 py-1.5 rounded-md bg-cyan-500 hover:bg-cyan-400 disabled:opacity-50 text-slate-950 text-xs font-semibold shrink-0"
            >
              <RefreshCw className={`w-3.5 h-3.5 ${recalculating ? 'animate-spin' : ''}`} />
              <span>{recalculating ? 'Calculating…' : 'Recalculate Now'}</span>
            </button>
          </div>

          {recalculating && (
            <StatusBanner
              variant="info"
              className="px-3 py-2 rounded-md bg-cyan-500/10 border border-cyan-500/30 text-cyan-200 text-xs font-mono"
            >
              Recalculating baselines from Prometheus…
            </StatusBanner>
          )}

          {loading ? (
            <LoadingSpinner message="Loading stored baselines…" />
          ) : error ? (
            <StatusBanner
              variant="error"
              className="p-4 rounded-md bg-rose-500/10 border border-rose-500/20 text-rose-300 text-xs"
            >
              {error}
            </StatusBanner>
          ) : baselines.length === 0 ? (
            <div className="p-8 text-center bg-slate-800/30 rounded-md border border-dashed border-slate-700">
              <TrendingUp className="w-8 h-8 text-slate-500 mx-auto mb-2" />
              <p className="text-xs text-slate-300 font-medium">No saved baselines found for this service</p>
              <p className="text-[11px] text-slate-400 mt-1">
                Click "Recalculate Now" to snapshot Prometheus telemetry for the {timeWindow} window.
              </p>
            </div>
          ) : (
            <div className="border border-slate-800 rounded-md overflow-x-auto">
              <table className="w-full text-left text-xs font-mono tabular-nums">
                <thead className="bg-slate-800/60 text-slate-400 border-b border-slate-800 text-[11px] uppercase">
                  <tr>
                    <th scope="col" className="p-3">Endpoint</th>
                    <th scope="col" className="p-3">Metric</th>
                    <th scope="col" className="p-3 text-right">Snapshot Value</th>
                    <th scope="col" className="p-3 text-right">Window</th>
                    <th scope="col" className="p-3 text-right">Updated</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-800/60 text-slate-200">
                  {baselines.map((b, idx) => {
                    const peers = quantilePeers.get(b.endpoint || '/');
                    const isBucketFloor =
                      (b.metric === 'latency_p95' || b.metric === 'latency_p50' || b.metric === 'latency_p99') &&
                      isMinBucketQuantileFloor(peers?.p95, peers?.p50);
                    return (
                      <tr key={idx} className="hover:bg-slate-800/30 transition">
                        <td className="p-3 text-slate-300 max-w-[200px] truncate" title={b.endpoint || '/'}>
                          {b.endpoint === '/' ? (
                            <span className="text-slate-400">/ (service)</span>
                          ) : (
                            b.endpoint
                          )}
                        </td>
                        <td className="p-3 font-semibold text-cyan-300">{b.metric}</td>
                        <td
                          className="p-3 text-right text-emerald-400 font-bold"
                          title={
                            isBucketFloor
                              ? 'Interpolated inside Prometheus’s 5 ms lowest histogram bucket (true percentile is ≤ 5 ms)'
                              : undefined
                          }
                        >
                          {b.metric.includes('latency')
                            ? formatMs(b.value * 1000)
                            : b.metric === 'error_rate'
                              ? formatErrorRate(b.value)
                              : formatRate(b.value)}
                          {isBucketFloor && (
                            <span className="ml-1.5 text-[10px] font-normal text-slate-400">≤5ms bucket</span>
                          )}
                        </td>
                        <td className="p-3 text-right text-slate-400">{b.window}</td>
                        <td
                          className="p-3 text-right text-slate-400 text-[10px]"
                          title={b.updatedAt ? new Date(b.updatedAt).toLocaleString() : undefined}
                        >
                          {b.updatedAt ? `${formatAge(b.updatedAt)} ago` : 'Recent'}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </div>

        {/* Footer */}
        <div className="p-3 bg-slate-800/40 border-t border-slate-800 flex justify-end">
          <button
            onClick={onClose}
            className="btn-press px-4 py-1.5 rounded-md bg-slate-800 hover:bg-slate-700 text-xs font-medium text-slate-300"
          >
            Close
          </button>
        </div>
      </div>
    </div>
  );
};
