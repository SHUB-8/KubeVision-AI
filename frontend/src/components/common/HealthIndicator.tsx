import React from 'react';
import { XCircle } from 'lucide-react';

interface HealthIndicatorProps {
  name: string;
  status?: string;
  compact?: boolean;
}

/**
 * Telemetry dependency indicator combining the quiet header status styling
 * with explicit icon alerts on error and screen-reader status labels.
 */
export const HealthIndicator: React.FC<HealthIndicatorProps> = ({
  name,
  status,
  compact = false,
}) => {
  const normalized = status?.trim().toLowerCase();
  const state: 'ok' | 'error' | 'checking' = !normalized
    ? 'checking'
    : normalized === 'not connected' || normalized.startsWith('error')
      ? 'error'
      : 'ok';

  const statusText = state === 'ok' ? 'connected' : state === 'error' ? `unavailable (${status})` : 'checking';

  return (
    <span
      className={`inline-flex items-center gap-1.5 font-mono ${compact ? 'text-[11px] text-slate-400' : 'text-xs text-slate-300'}`}
      title={status ? `${name}: ${status}` : `${name}: checking…`}
    >
      {state === 'error' ? (
        <XCircle className="w-3 h-3 text-rose-400 shrink-0" aria-hidden="true" />
      ) : (
        <span
          aria-hidden="true"
          className={`w-1.5 h-1.5 rounded-full shrink-0 ${
            state === 'ok' ? 'bg-emerald-500' : 'bg-slate-500'
          }`}
        />
      )}
      <span>{name}</span>
      <span className="sr-only"> {statusText}</span>
    </span>
  );
};
