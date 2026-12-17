import React from 'react';
import { Endpoint } from '../../types/api';
import { formatErrorRate, formatMs, formatRate } from '../../lib/format';
import { classifyThreshold, DEFAULT_THRESHOLDS, severityTextClass } from '../../lib/thresholds';
import { ThresholdValue } from '../common/ThresholdValue';
import { StatusBanner } from '../common/StatusBanner';

interface EndpointListProps {
  endpoints: Endpoint[];
  loading?: boolean;
  errorWarningThreshold?: number;
  errorCriticalThreshold?: number;
  latencyWarningThreshold?: number;
  latencyCriticalThreshold?: number;
}

export const EndpointList: React.FC<EndpointListProps> = ({
  endpoints,
  loading,
  errorWarningThreshold = DEFAULT_THRESHOLDS.errorRateWarning,
  errorCriticalThreshold = DEFAULT_THRESHOLDS.errorRateCritical,
  latencyWarningThreshold = DEFAULT_THRESHOLDS.latencyWarning,
  latencyCriticalThreshold = DEFAULT_THRESHOLDS.latencyCritical,
}) => {
  if (loading) {
    return (
      <StatusBanner className="py-6 text-center text-xs text-slate-400 font-mono">
        Querying endpoint metrics…
      </StatusBanner>
    );
  }

  if (endpoints.length === 0) {
    return (
      <div className="p-4 text-center text-xs text-slate-400 italic bg-slate-900/40 rounded-md border border-slate-800">
        No active endpoint transactions recorded in this time window.
      </div>
    );
  }

  return (
    <div className="overflow-x-auto rounded-md border border-slate-800 bg-slate-950/40 shadow-inner">
      <table className="w-full text-left text-xs font-mono tabular-nums">
        <thead className="bg-slate-900/80 text-slate-400 border-b border-slate-800 text-[10px] uppercase tracking-wider">
          <tr>
            <th scope="col" className="p-3">Endpoint Route</th>
            <th scope="col" className="p-3">Method</th>
            <th scope="col" className="p-3 text-right">Req Rate</th>
            <th scope="col" className="p-3 text-right">Error Rate</th>
            <th scope="col" className="p-3 text-right">P50</th>
            <th scope="col" className="p-3 text-right">P95</th>
            <th scope="col" className="p-3 text-right">P99</th>
          </tr>
        </thead>
        <tbody className="divide-y divide-slate-800/60">
          {endpoints.map((ep, idx) => {
            const errorSeverity = classifyThreshold(ep.errorRate, errorWarningThreshold, errorCriticalThreshold);
            const p95Severity = classifyThreshold(ep.latencyP95, latencyWarningThreshold, latencyCriticalThreshold);

            return (
              <tr key={idx} className="hover:bg-slate-800/40 transition">
                <td className="p-3 font-medium text-cyan-300 break-all max-w-xs">
                  {ep.path}
                </td>
                <td className="p-3">
                  <span className="px-1.5 py-0.5 rounded text-[10px] bg-slate-800 border border-slate-700 font-semibold text-slate-300">
                    {ep.method || 'RPC'}
                  </span>
                </td>
                <td className="p-3 text-right text-slate-200">
                  {ep.rate > 0 ? (
                    formatRate(ep.rate)
                  ) : (
                    <span className="text-slate-400">not measured</span>
                  )}
                </td>
                <td className={`p-3 text-right font-semibold ${ep.rate > 0 ? severityTextClass(errorSeverity, 'text-slate-400') : 'text-slate-400'}`}>
                  {ep.rate > 0 ? (
                    <ThresholdValue severity={errorSeverity}>
                      {formatErrorRate(ep.errorRate)}
                    </ThresholdValue>
                  ) : (
                    'not measured'
                  )}
                  {ep.rate > 0 && ep.errorRateSource && ep.errorRateSource !== 'metrics' && (
                    <span className="ml-1 text-[9px] font-normal text-slate-400">{ep.errorRateSource}</span>
                  )}
                </td>
                <td className="p-3 text-right text-slate-300">
                  {ep.latencyP50 > 0 ? (
                    formatMs(ep.latencyP50 * 1000)
                  ) : (
                    <span className="text-slate-400">not measured</span>
                  )}
                </td>
                <td className={`p-3 text-right font-semibold ${severityTextClass(p95Severity)}`}>
                  {ep.latencyP95 > 0 ? (
                    <ThresholdValue severity={p95Severity}>
                      {formatMs(ep.latencyP95 * 1000)}
                    </ThresholdValue>
                  ) : (
                    <span className="text-slate-400">not measured</span>
                  )}
                </td>
                <td className="p-3 text-right text-slate-400">
                  {ep.latencyP99 > 0 ? (
                    formatMs(ep.latencyP99 * 1000)
                  ) : (
                    <span className="text-slate-400">not measured</span>
                  )}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
};
