import React from 'react';
import { CheckCircle2, AlertTriangle, XCircle, CircleDashed } from 'lucide-react';

interface StatusBadgeProps {
  status: string;
  size?: 'sm' | 'md';
}

export const StatusBadge: React.FC<StatusBadgeProps> = ({ status, size = 'md' }) => {
  const s = status?.toLowerCase() || 'unknown';

  const isSuccess = ['running', 'healthy', 'bound', 'ok', 'ready', 'succeeded'].includes(s);
  const isWarning = ['pending', 'degraded', 'warning', 'unknown'].includes(s);
  const isError = [
    'failed',
    'error',
    'crashloopbackoff',
    'notready',
    'imagepullbackoff',
    'errimagepull',
    'oomkilled',
    'createcontainerconfigerror',
  ].includes(s);

  const colorClasses = isSuccess
    ? 'bg-emerald-500/10 text-emerald-400 border-emerald-500/40'
    : isWarning
      ? 'bg-amber-500/10 text-amber-300 border-amber-500/40'
      : isError
        ? 'bg-rose-500/10 text-rose-300 border-rose-500/40'
        : 'bg-slate-800 text-slate-300 border-slate-500/60';

  const sizeClasses = size === 'sm' ? 'px-2 py-0.5 text-[11px]' : 'px-2.5 py-1 text-xs';
  const iconSize = size === 'sm' ? 'w-3 h-3' : 'w-3.5 h-3.5';

  return (
    <span
      className={`inline-flex items-center gap-1.5 rounded border font-mono font-medium ${colorClasses} ${sizeClasses}`}
    >
      {isSuccess ? (
        <CheckCircle2 className={`${iconSize} shrink-0`} aria-hidden="true" />
      ) : isWarning ? (
        <AlertTriangle className={`${iconSize} shrink-0`} aria-hidden="true" />
      ) : isError ? (
        <XCircle className={`${iconSize} shrink-0`} aria-hidden="true" />
      ) : (
        <CircleDashed className={`${iconSize} shrink-0`} aria-hidden="true" />
      )}
      {status}
    </span>
  );
};
