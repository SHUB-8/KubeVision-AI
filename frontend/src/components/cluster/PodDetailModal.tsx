import React from 'react';
import { PodInfo } from '../../types/api';
import { useApp } from '../../context/useApp';
import { useDialogFocus } from '../../hooks/useDialogFocus';
import { X, Cpu, Terminal } from 'lucide-react';
import { StatusBadge } from '../common/StatusBadge';
import { IconButton } from '../common/IconButton';
import { ThresholdValue } from '../common/ThresholdValue';
import { formatAge, formatCores, formatBytes } from '../../lib/format';

interface PodDetailModalProps {
  pod: PodInfo;
  onClose: () => void;
}

export const PodDetailModal: React.FC<PodDetailModalProps> = ({ pod, onClose }) => {
  const { config, openLogs } = useApp();
  const cpuWarn = config?.thresholds.cpuWarning ?? 0.7;
  const cpuCrit = config?.thresholds.cpuCritical ?? 0.9;
  const memWarn = config?.thresholds.memoryWarning ?? 0.7;
  const memCrit = config?.thresholds.memoryCritical ?? 0.9;
  const dialogRef = useDialogFocus(onClose);

  const handleOpenLogs = () => {
    openLogs({ service: null, pod: pod.name });
    onClose();
  };

  return (
    <div
      className="kv-backdrop fixed inset-0 z-50 flex items-center justify-center p-4 bg-slate-950/80"
      onClick={onClose}
      role="dialog"
      aria-modal="true"
      aria-labelledby="pod-modal-title"
    >
      <div
        ref={dialogRef}
        tabIndex={-1}
        className="kv-modal bg-slate-900 border border-slate-700/80 rounded-md w-full max-w-lg max-h-[85vh] overflow-hidden flex flex-col focus:outline-none"
        onClick={(e) => e.stopPropagation()}
      >
        {/* Header */}
        <div className="p-4 border-b border-slate-800 flex items-center justify-between bg-slate-800/40 shrink-0">
          <div className="flex items-center gap-3">
            <div className="p-2 rounded-md bg-cyan-500/10 border border-cyan-500/20 text-cyan-400">
              <Cpu className="w-5 h-5" />
            </div>
            <div>
              <h3 id="pod-modal-title" className="text-sm font-bold text-slate-100 truncate max-w-sm" title={pod.name}>
                {pod.name}
              </h3>
              <p className="text-xs text-slate-400 font-mono">
                Kubernetes Pod
              </p>
            </div>
          </div>
          <IconButton
            onClick={onClose}
            label="Close pod modal"
            className="text-slate-400 hover:text-slate-200 hover:bg-slate-800"
          >
            <X className="w-5 h-5" aria-hidden="true" />
          </IconButton>
        </div>

        {/* Content */}
        <div className="p-6 space-y-4 font-mono text-xs overflow-y-auto flex-1">
          <div className="grid grid-cols-2 gap-3 p-4 bg-slate-800/50 rounded-md border border-slate-700/60">
            <div>
              <span className="text-slate-400 text-[10px] block">Status</span>
              <div className="flex items-center gap-1.5 flex-wrap mt-0.5">
                <StatusBadge
                  status={pod.waitingReason || (!pod.ready && pod.status === 'Running' ? 'NotReady' : pod.status)}
                  size="sm"
                />
                {!pod.ready && pod.status === 'Running' && pod.waitingReason && (
                  <span className="text-[10px] text-amber-400">NotReady</span>
                )}
              </div>
            </div>
            <div>
              <span className="text-slate-400 text-[10px] block">Restarts</span>
              <span className={`font-semibold ${pod.restarts > 0 ? 'text-amber-400' : 'text-slate-200'}`}>
                {pod.restarts} times
              </span>
            </div>
            {(pod.waitingReason || pod.terminatedReason) && (
              <div className="col-span-2 flex flex-wrap gap-3 pt-1 border-t border-slate-700/50">
                {pod.waitingReason && (
                  <div>
                    <span className="text-slate-400 text-[10px] block">Waiting Reason</span>
                    <span className="text-rose-300 font-semibold">{pod.waitingReason}</span>
                  </div>
                )}
                {pod.terminatedReason && (
                  <div>
                    <span className="text-slate-400 text-[10px] block">Last Terminated</span>
                    <span className="text-amber-300 font-semibold">{pod.terminatedReason}</span>
                  </div>
                )}
              </div>
            )}
            <div>
              <span className="text-slate-400 text-[10px] block">Pod IP</span>
              <span className="text-cyan-300 font-semibold">{pod.ip || 'Pending'}</span>
            </div>
            <div>
              <span className="text-slate-400 text-[10px] block">Worker Node</span>
              <span className="text-slate-200">{pod.node || 'unassigned'}</span>
            </div>
            <div>
              <span className="text-slate-400 text-[10px] block">Namespace</span>
              <span className="text-slate-300">{pod.namespace}</span>
            </div>
            <div>
              <span className="text-slate-400 text-[10px] block">Age</span>
              <span
                className="text-slate-300 truncate block"
                title={pod.age ? new Date(pod.age).toLocaleString() : undefined}
              >
                {formatAge(pod.age)}
              </span>
            </div>
          </div>

          {/* Resource Usage (CPU & Memory) */}
          <div className="p-4 bg-slate-800/50 rounded-md border border-slate-700/60 space-y-3">
            <div>
              <div className="flex justify-between items-center mb-1">
                <span className="text-slate-400 text-[10px]">CPU Usage</span>
                <ThresholdValue
                  severity={
                    pod.cpuLimitCores && pod.cpuUsageCores
                      ? pod.cpuUsageCores / pod.cpuLimitCores > cpuCrit
                        ? 'crit'
                        : pod.cpuUsageCores / pod.cpuLimitCores > cpuWarn
                          ? 'warn'
                          : 'normal'
                      : 'normal'
                  }
                  className="text-slate-200"
                >
                  {formatCores(pod.cpuUsageCores)}
                  {pod.cpuLimitCores ? ` / ${formatCores(pod.cpuLimitCores)} limit` : ''}
                </ThresholdValue>
              </div>
              {pod.cpuLimitCores && pod.cpuUsageCores ? (
                <div
                  role="progressbar"
                  aria-label="CPU usage percentage"
                  aria-valuemin={0}
                  aria-valuemax={100}
                  aria-valuenow={Math.round(
                    Math.min(100, (pod.cpuUsageCores / pod.cpuLimitCores) * 100),
                  )}
                  className="w-full bg-slate-700/50 h-1.5 rounded-full overflow-hidden"
                >
                  <div
                    className={`h-full rounded-full transition-[width,background-color] duration-200 ease-[var(--ease-out)] ${
                      pod.cpuUsageCores / pod.cpuLimitCores > cpuCrit
                        ? 'bg-rose-500 kv-striped-error'
                        : pod.cpuUsageCores / pod.cpuLimitCores > cpuWarn
                          ? 'bg-amber-400'
                          : 'bg-cyan-400'
                    }`}
                    style={{ width: `${Math.min(100, (pod.cpuUsageCores / pod.cpuLimitCores) * 100)}%` }}
                  />
                </div>
              ) : null}
            </div>

            <div>
              <div className="flex justify-between items-center mb-1">
                <span className="text-slate-400 text-[10px]">Memory (Working Set)</span>
                <ThresholdValue
                  severity={
                    pod.memoryLimitBytes && pod.memoryUsageBytes
                      ? pod.memoryUsageBytes / pod.memoryLimitBytes > memCrit
                        ? 'crit'
                        : pod.memoryUsageBytes / pod.memoryLimitBytes > memWarn
                          ? 'warn'
                          : 'normal'
                      : 'normal'
                  }
                  className="text-slate-200"
                >
                  {formatBytes(pod.memoryUsageBytes)}
                  {pod.memoryLimitBytes ? ` / ${formatBytes(pod.memoryLimitBytes)} limit` : ''}
                </ThresholdValue>
              </div>
              {pod.memoryLimitBytes && pod.memoryUsageBytes ? (
                <div
                  role="progressbar"
                  aria-label="Memory usage percentage"
                  aria-valuemin={0}
                  aria-valuemax={100}
                  aria-valuenow={Math.round(
                    Math.min(100, (pod.memoryUsageBytes / pod.memoryLimitBytes) * 100),
                  )}
                  className="w-full bg-slate-700/50 h-1.5 rounded-full overflow-hidden"
                >
                  <div
                    className={`h-full rounded-full transition-[width,background-color] duration-200 ease-[var(--ease-out)] ${
                      pod.memoryUsageBytes / pod.memoryLimitBytes > memCrit
                        ? 'bg-rose-500 kv-striped-error'
                        : pod.memoryUsageBytes / pod.memoryLimitBytes > memWarn
                        ? 'bg-amber-400'
                        : 'bg-emerald-400'
                    }`}
                    style={{ width: `${Math.min(100, (pod.memoryUsageBytes / pod.memoryLimitBytes) * 100)}%` }}
                  />
                </div>
              ) : null}
            </div>
          </div>
        </div>

        {/* Footer */}
        <div className="p-4 bg-slate-800/40 border-t border-slate-800 flex justify-between items-center">
          <button
            onClick={handleOpenLogs}
            className="btn-press flex items-center gap-1.5 px-3 py-1.5 rounded-md bg-cyan-500 hover:bg-cyan-400 text-slate-950 text-xs font-semibold"
          >
            <Terminal className="w-3.5 h-3.5" />
            <span>Stream Pod Logs</span>
          </button>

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
