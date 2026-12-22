import React, { useMemo, useState } from 'react';
import { LogEntry } from '../../types/api';
import { classifyLogLevel, unwrapLogLine } from '../../lib/logs';
import { Copy, Check } from 'lucide-react';
import { IconButton } from '../common/IconButton';

interface LogEntryRowProps {
  entry: LogEntry;
  rawMode?: boolean;
  showK8sMetadata?: boolean;
  /** When provided, the pod badge becomes a button that isolates this pod's stream. */
  onPodClick?: (pod: string) => void;
}

/**
 * Pod names share a long deployment/replicaset prefix and differ only in the
 * final hash, so a plain trailing truncation hides exactly the characters that
 * tell two replicas apart. Keep a head and the last four characters instead.
 */
const middleEllipsis = (value: string, head = 15, tail = 4): string => {
  if (value.length <= head + tail + 1) return value;
  return `${value.slice(0, head)}…${value.slice(-tail)}`;
};

export const LogEntryRow: React.FC<LogEntryRowProps> = React.memo(({
  entry,
  rawMode,
  showK8sMetadata = true,
  onPodClick,
}) => {
  const [copied, setCopied] = useState(false);

  const copyLine = () => {
    if (!navigator.clipboard?.writeText) return;
    void navigator.clipboard.writeText(entry.line).then(() => {
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    }).catch(() => {});
  };

  const isRaw = Boolean(rawMode);
  const {
    message: displayMessage,
    errorDetail,
    isEmpty: isEmptyLine,
  } = useMemo(() => unwrapLogLine(entry.line, isRaw), [entry.line, isRaw]);

  const level = useMemo(() => classifyLogLevel(entry.line, isRaw), [entry.line, isRaw]);
  const levelBadgeColor =
    level === 'ERROR'
      ? 'text-rose-400 bg-rose-500/10 border-rose-500/30 font-bold'
      : level === 'WARN'
        ? 'text-amber-400 bg-amber-500/10 border-amber-500/30'
        : level === 'DEBUG'
          ? 'text-slate-400 bg-slate-800 border-slate-700'
          : 'text-cyan-400 bg-cyan-500/10 border-cyan-500/20';

  // Format timestamp (nanoseconds to date)
  const formattedTime = useMemo(() => {
    try {
      const tsNum = Number(entry.timestamp);
      if (!isNaN(tsNum)) {
        const ms = tsNum > 1e15 ? tsNum / 1e6 : tsNum;
        return new Date(ms).toLocaleTimeString();
      }
    } catch {
      // fallback
    }
    return 'Recent';
  }, [entry.timestamp]);

  const podName = entry.labels?.kubernetes_pod_name || entry.labels?.pod || entry.stream || 'pod';
  const podLabel = middleEllipsis(podName);

  return (
    <div className="group flex items-start gap-3 px-3 py-2 hover:bg-slate-800/40 text-xs font-mono transition border-b border-slate-800/40">
      {/* Timestamp */}
      <span className="text-slate-400 text-[10px] whitespace-nowrap shrink-0 pt-0.5 select-none">
        {formattedTime}
      </span>

      {/* Level Badge */}
      <span
        className={`px-1.5 py-0.2 text-[9px] rounded font-mono border uppercase tracking-wider shrink-0 ${levelBadgeColor}`}
      >
        {level}
      </span>

      {/* Pod badge — click to isolate this pod's stream */}
      {showK8sMetadata && (
        onPodClick ? (
          <button
            onClick={() => onPodClick(podName)}
            className="text-[10px] px-2 py-0.5 rounded bg-slate-800/80 text-slate-300 border border-slate-700/60 truncate max-w-[140px] shrink-0 hover:text-cyan-300 hover:border-cyan-500/40 transition-colors"
            title={`Show only logs from ${podName}`}
          >
            {podLabel}
          </button>
        ) : (
          <span
            className="text-[10px] px-2 py-0.5 rounded bg-slate-800/80 text-slate-300 border border-slate-700/60 truncate max-w-[140px] shrink-0"
            title={podName}
          >
            {podLabel}
          </span>
        )
      )}

      {/* Log message + optional structured error detail */}
      <div
        className={`flex-1 break-all leading-relaxed overflow-hidden ${
          isEmptyLine ? 'text-[var(--color-text-muted)] italic' : 'text-slate-200'
        }`}
      >
        <span>{displayMessage}</span>
        {errorDetail && !rawMode && (
          <span className="ml-2 text-rose-300 break-all">{errorDetail}</span>
        )}
      </div>

      {/* Copy button — always reachable by keyboard Tab (`focus:opacity-100`) */}
      <IconButton
        label="Copy log line"
        revealOnHoverOrFocus
        onClick={copyLine}
        className="text-slate-400 hover:text-cyan-400 shrink-0"
      >
        {copied ? <Check className="w-3.5 h-3.5 text-emerald-400" aria-hidden="true" /> : <Copy className="w-3.5 h-3.5" aria-hidden="true" />}
      </IconButton>
      <span role="status" aria-live="polite" className="sr-only">
        {copied ? 'Copied log line to clipboard' : ''}
      </span>
    </div>
  );
});

LogEntryRow.displayName = 'LogEntryRow';
