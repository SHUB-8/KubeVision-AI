import React, { useState } from 'react';
import { LogEntry } from '../../types/api';
import { Copy, Check } from 'lucide-react';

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

export const LogEntryRow: React.FC<LogEntryRowProps> = ({
  entry,
  rawMode,
  showK8sMetadata = true,
  onPodClick,
}) => {
  const [copied, setCopied] = useState(false);

  const copyLine = () => {
    navigator.clipboard.writeText(entry.line);
    setCopied(true);
    setTimeout(() => setCopied(false), 1500);
  };

  // Detect log level
  let level = 'INFO';
  let levelBadgeColor = 'text-cyan-400 bg-cyan-500/10 border-cyan-500/20';

  const lineLower = entry.line.toLowerCase();
  if (
    lineLower.includes('error') ||
    lineLower.includes('fail') ||
    lineLower.includes('fatal') ||
    lineLower.includes('panic') ||
    lineLower.includes('exception')
  ) {
    level = 'ERROR';
    levelBadgeColor = 'text-rose-400 bg-rose-500/10 border-rose-500/30 font-bold';
  } else if (lineLower.includes('warn')) {
    level = 'WARN';
    levelBadgeColor = 'text-amber-400 bg-amber-500/10 border-amber-500/30';
  } else if (lineLower.includes('debug')) {
    level = 'DEBUG';
    levelBadgeColor = 'text-slate-400 bg-slate-800 border-slate-700';
  }

  // Parse JSON if possible. When Fluent Bit emits an empty `log: ""` record
  // (e.g. a blank stdout newline), render an explicit quiet marker rather than
  // dumping the entire Fluent Bit container-metadata envelope in parsed mode.
  let displayMessage = entry.line;
  let isEmptyLine = false;
  let parsedJson: any = null;
  if (!rawMode) {
    try {
      parsedJson = JSON.parse(entry.line);
      if (typeof parsedJson.log === 'string') {
        const trimmed = parsedJson.log.trim();
        if (trimmed === '') {
          isEmptyLine = true;
          displayMessage = '(empty stdout line)';
        } else {
          displayMessage = trimmed;
        }
      } else if (typeof parsedJson.message === 'string') {
        const trimmed = parsedJson.message.trim();
        if (trimmed === '') {
          isEmptyLine = true;
          displayMessage = '(empty log line)';
        } else {
          displayMessage = trimmed;
        }
      }
    } catch {
      // not json
    }
  }

  // Format timestamp (nanoseconds to date)
  let formattedTime = 'Recent';
  try {
    const tsNum = Number(entry.timestamp);
    if (!isNaN(tsNum)) {
      const ms = tsNum > 1e15 ? tsNum / 1e6 : tsNum;
      formattedTime = new Date(ms).toLocaleTimeString();
    }
  } catch {
    // fallback
  }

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

      {/* Log message */}
      <div
        className={`flex-1 break-all leading-relaxed overflow-hidden ${
          isEmptyLine ? 'text-slate-500 italic' : 'text-slate-200'
        }`}
      >
        {displayMessage}
      </div>

      {/* Copy button */}
      <button
        onClick={copyLine}
        className="opacity-0 group-hover:opacity-100 p-1 text-slate-400 hover:text-cyan-400 rounded transition shrink-0"
        title="Copy log line"
      >
        {copied ? <Check className="w-3.5 h-3.5 text-emerald-400" /> : <Copy className="w-3.5 h-3.5" />}
      </button>
    </div>
  );
};
