import { ERROR_LOG_PATTERN, WARN_LOG_PATTERN, DEBUG_LOG_PATTERN } from './logPatterns';
import type { LogEntry } from '../types/api';

const WINDOW_UNIT_MS: Record<string, number> = {
  ms: 1,
  s: 1e3,
  m: 6e4,
  h: 36e5,
  d: 864e5,
  w: 6048e5,
};

/** Parses Prometheus-style durations ("5m", "24h") to milliseconds, defaulting to 1h. */
export function windowDurationMs(window: string): number {
  let total = 0;
  for (const [, value, unit] of window.matchAll(/(\d+(?:\.\d+)?)(ms|s|m|h|d|w)/g)) {
    total += Number(value) * WINDOW_UNIT_MS[unit];
  }
  return total > 0 ? total : 3_600_000;
}

/** Converts epoch milliseconds to a Loki unix-nanosecond string using BigInt. */
export function toUnixNanos(ms: number): string {
  return (BigInt(Math.floor(ms)) * 1_000_000n).toString();
}

export type LogSeverity = 'ERROR' | 'WARN' | 'INFO' | 'DEBUG';

export interface UnwrappedLogLine {
  message: string;
  errorDetail?: string;
  level?: LogSeverity;
  isEmpty: boolean;
  parsedJson: Record<string, unknown> | null;
}

const ERROR_KEYS = ['error', 'err', 'exception', 'reason', 'cause', 'stacktrace', 'stack'] as const;
const SEVERITY_FAILURE_WORDS = /\b(error|fail(ed|ure)?|fatal|panic|exception|deadline|timeout|refused)\b/i;

function extractStringValue(val: unknown): string | undefined {
  if (typeof val === 'string') {
    const trimmed = val.trim();
    return trimmed === '' ? undefined : trimmed;
  }
  if (val && typeof val === 'object' && !Array.isArray(val)) {
    const rec = val as Record<string, unknown>;
    if (typeof rec.message === 'string' && rec.message.trim() !== '') {
      return rec.message.trim();
    }
    try {
      const serialized = JSON.stringify(val);
      return serialized && serialized !== '{}' ? serialized : undefined;
    } catch {
      return undefined;
    }
  }
  return undefined;
}

function normalizeSeverity(parsed: Record<string, unknown>): LogSeverity | undefined {
  const raw = parsed.level ?? parsed.severity ?? parsed.lvl;
  if (typeof raw !== 'string') return undefined;
  const s = raw.trim().toLowerCase();
  if (!s) return undefined;
  if (s === 'err' || s === 'error' || s === 'fatal' || s === 'crit' || s === 'critical' || s === 'panic') {
    return 'ERROR';
  }
  if (s === 'warn' || s === 'warning') return 'WARN';
  if (s === 'debug' || s === 'trace') return 'DEBUG';
  if (s === 'info' || s === 'information' || s === 'notice') return 'INFO';
  return undefined;
}

function parseJsonObject(raw: string): Record<string, unknown> | null {
  const trimmed = raw.trim();
  if (!trimmed.startsWith('{')) return null;
  try {
    const parsed = JSON.parse(trimmed);
    return parsed && typeof parsed === 'object' && !Array.isArray(parsed)
      ? (parsed as Record<string, unknown>)
      : null;
  } catch {
    return null;
  }
}

function extractErrorDetail(parsed: Record<string, unknown>, baseMessage: string): string | undefined {
  const baseLower = baseMessage.toLowerCase();
  for (const key of ERROR_KEYS) {
    const detail = extractStringValue(parsed[key]);
    if (detail && !baseLower.includes(detail.toLowerCase())) {
      return detail;
    }
  }
  return undefined;
}

/**
 * Unwraps Fluent Bit / structured JSON log envelopes into a display message,
 * optional trailing `errorDetail`, and normalized severity while preserving the
 * parsed payload for inspection.
 */
export function unwrapLogLine(line: string, rawMode = false): UnwrappedLogLine {
  if (rawMode) {
    return { message: line, isEmpty: false, parsedJson: null };
  }
  const outer = parseJsonObject(line);
  if (!outer) {
    return { message: line, isEmpty: false, parsedJson: null };
  }

  let parsed = outer;
  if (typeof outer.log === 'string') {
    const innerLog = outer.log.trim();
    if (innerLog === '') {
      return { message: '(empty stdout line)', isEmpty: true, level: normalizeSeverity(outer), parsedJson: outer };
    }
    const nested = parseJsonObject(innerLog);
    if (!nested) {
      return {
        message: innerLog,
        errorDetail: extractErrorDetail(outer, innerLog),
        level: normalizeSeverity(outer),
        isEmpty: false,
        parsedJson: outer,
      };
    }
    parsed = { ...outer, ...nested };
  }

  const level = normalizeSeverity(parsed);
  const rawMsg = parsed.message ?? parsed.msg;
  if (typeof rawMsg === 'string') {
    const msg = rawMsg.trim();
    const errorDetail = extractErrorDetail(parsed, msg);
    if (msg === '') {
      if (errorDetail) {
        return { message: errorDetail, level: level ?? 'ERROR', isEmpty: false, parsedJson: parsed };
      }
      return { message: '(empty log line)', level, isEmpty: true, parsedJson: parsed };
    }
    return { message: msg, errorDetail, level, isEmpty: false, parsedJson: parsed };
  }

  const standaloneError = extractErrorDetail(parsed, '');
  if (standaloneError) {
    return { message: standaloneError, level: level ?? 'ERROR', isEmpty: false, parsedJson: parsed };
  }

  return { message: line, level, isEmpty: false, parsedJson: parsed };
}

/**
 * Evaluates whether a log entry indicates a warning/error condition using
 * structured severity/error fields when present, falling back to regex checks
 * on unwrapped text (avoiding false positives inside collector metadata labels).
 */
export function matchesSuspiciousLog(line: string, pattern: RegExp): boolean {
  const { message, errorDetail, level, parsedJson } = unwrapLogLine(line);
  if (level === 'ERROR' || level === 'WARN') return true;
  if (errorDetail) return true;
  if (pattern.test(message)) return true;
  if (parsedJson) {
    const status = parsedJson.status ?? parsedJson.statusCode ?? parsedJson.code;
    if (typeof status === 'number' && status >= 400) return true;
    if (typeof status === 'string' && /^(?:[45]\d\d|error|failed|deadline_exceeded|unavailable|internal)$/i.test(status)) {
      return true;
    }
  }
  return SEVERITY_FAILURE_WORDS.test(errorDetail ?? '');
}

/**
 * Classifies a log line into ERROR, WARN, INFO, or DEBUG using structured fields
 * first and falling back to unwrapped text keyword patterns.
 */
export function classifyLogLevel(line: string, rawMode = false): LogSeverity {
  const { message, errorDetail, level: parsedLevel } = unwrapLogLine(line, rawMode);
  const combinedText = `${message} ${errorDetail ?? ''}`;
  const hasFailureKeyword = ERROR_LOG_PATTERN.test(combinedText);

  if (parsedLevel === 'ERROR' || (errorDetail && hasFailureKeyword) || (!parsedLevel && hasFailureKeyword)) {
    return 'ERROR';
  }
  if (parsedLevel === 'WARN' || errorDetail || (!parsedLevel && WARN_LOG_PATTERN.test(combinedText))) {
    return 'WARN';
  }
  if (parsedLevel === 'DEBUG' || (!parsedLevel && DEBUG_LOG_PATTERN.test(combinedText))) {
    return 'DEBUG';
  }
  return 'INFO';
}

export function getLogEntryPod(entry: LogEntry): string {
  return entry.labels?.kubernetes_pod_name || entry.labels?.pod || entry.stream || 'unknown';
}

/** LogQL regex pushed down during caller fallback to match failure/warning records without pulling INFO chatter. */
export const CALLER_FAILURE_LOGQL_FILTER =
  'error|warn|fail|fatal|panic|exception|timeout|deadline|refused';

function escapeRegexLiteral(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

/**
 * Builds a strict LogQL regex matching ONLY verbatim telemetry/K8s identifiers
 * (K8s service names, exact observed `rpc.service` / `server.address`, or `trace_id`s).
 * Never chops stems or guesses plurals.
 */
export function buildStrictIdentifierRegex(identifiers: readonly (string | undefined | null)[]): string {
  const escaped = new Set<string>();
  for (const raw of identifiers) {
    const trimmed = raw?.trim();
    if (!trimmed || trimmed.length < 2) continue;
    escaped.add(escapeRegexLiteral(trimmed));
  }
  const items = Array.from(escaped);
  if (items.length === 0) return '';
  return items.length === 1 ? items[0] : `(?:${items.join('|')})`;
}

const UUID_PATTERN = /\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/gi;
const HEX_ID_PATTERN = /\b(?:0x[0-9a-f]+|(?=[0-9a-f]*\d)[0-9a-f]{8,})\b/gi;
const IPV4_PORT_PATTERN = /\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b/g;
const NUMBER_PATTERN = /\b\d+(?:\.\d+)?\b/g;

/** Normalizes volatile IDs/IPs/numbers in a log line into placeholders for pattern grouping. */
export function normalizeLogPattern(
  line: string,
  rawMode = false,
): { level: LogSeverity; patternText: string; patternKey: string } {
  const level = classifyLogLevel(line, rawMode);
  const { message, errorDetail } = unwrapLogLine(line, rawMode);
  const rawSummary = errorDetail ? `${message} — ${errorDetail}` : message;
  const patternText = rawSummary
    .replace(UUID_PATTERN, '<uuid>')
    .replace(IPV4_PORT_PATTERN, '<ip>')
    .replace(HEX_ID_PATTERN, '<hex>')
    .replace(NUMBER_PATTERN, '<n>')
    .replace(/\s+/g, ' ')
    .trim();

  return {
    level,
    patternText: patternText || '(empty)',
    patternKey: `${level}:${patternText}`,
  };
}

export interface NormalizedLogGroup {
  key: string;
  level: LogSeverity;
  patternText: string;
  count: number;
  representative: LogEntry;
  samples: LogEntry[];
  pods: string[];
  latestTimestamp: string;
}

/** Collapses repeated variable log lines into deduplicated pattern groups (newest first). */
export function groupLogEntriesByPattern(
  entries: readonly LogEntry[],
  rawMode = false,
): NormalizedLogGroup[] {
  const groups = new Map<string, NormalizedLogGroup>();
  const podSets = new Map<string, Set<string>>();

  for (const entry of entries) {
    const { level, patternText, patternKey } = normalizeLogPattern(entry.line, rawMode);
    const pod = getLogEntryPod(entry);
    const existing = groups.get(patternKey);
    if (!existing) {
      groups.set(patternKey, {
        key: patternKey,
        level,
        patternText,
        count: 1,
        representative: entry,
        samples: [entry],
        pods: [pod],
        latestTimestamp: entry.timestamp,
      });
      podSets.set(patternKey, new Set([pod]));
      continue;
    }

    existing.count += 1;
    if (existing.samples.length < 5) {
      existing.samples.push(entry);
    }
    const pset = podSets.get(patternKey)!;
    if (!pset.has(pod)) {
      pset.add(pod);
      existing.pods.push(pod);
    }
    if (Number(entry.timestamp) > Number(existing.latestTimestamp)) {
      existing.latestTimestamp = entry.timestamp;
      existing.representative = entry;
    }
  }

  return Array.from(groups.values()).sort(
    (a, b) => Number(b.latestTimestamp) - Number(a.latestTimestamp) || b.count - a.count,
  );
}

export function formatLogTimestampIso(timestamp: string): string {
  const num = Number(timestamp);
  if (!Number.isFinite(num)) return timestamp;
  const ms = num > 1e15 ? num / 1e6 : num;
  const d = new Date(ms);
  return Number.isNaN(d.getTime()) ? timestamp : d.toISOString();
}

export function escapeCsvCell(value: string): string {
  const safe = /^[=+\-@\t\r]/.test(value) ? `'${value}` : value;
  if (/[",\n\r]/.test(safe)) {
    return `"${safe.replace(/"/g, '""')}"`;
  }
  return safe;
}

export function formatLogsAsText(entries: LogEntry[]): string {
  return entries
    .map((entry) => {
      const ts = formatLogTimestampIso(entry.timestamp);
      const pod = getLogEntryPod(entry);
      const level = classifyLogLevel(entry.line);
      const unwrapped = unwrapLogLine(entry.line);
      const msg = unwrapped.errorDetail ? `${unwrapped.message} (${unwrapped.errorDetail})` : unwrapped.message;
      return `${ts} [${level}] ${pod}: ${msg}`;
    })
    .join('\n');
}

export function formatLogsAsJson(entries: LogEntry[]): string {
  return JSON.stringify(
    entries.map((entry) => {
      const unwrapped = unwrapLogLine(entry.line);
      return {
        timestamp: entry.timestamp,
        isoTime: formatLogTimestampIso(entry.timestamp),
        level: classifyLogLevel(entry.line),
        pod: getLogEntryPod(entry),
        message: unwrapped.message,
        ...(unwrapped.errorDetail ? { errorDetail: unwrapped.errorDetail } : {}),
        raw: entry.line,
      };
    }),
    null,
    2,
  );
}

export function formatLogsAsCsv(entries: LogEntry[]): string {
  const header = 'timestamp,level,pod,message,raw';
  const rows = entries.map((entry) => {
    const unwrapped = unwrapLogLine(entry.line);
    const msg = unwrapped.errorDetail ? `${unwrapped.message} (${unwrapped.errorDetail})` : unwrapped.message;
    return [
      escapeCsvCell(formatLogTimestampIso(entry.timestamp)),
      escapeCsvCell(classifyLogLevel(entry.line)),
      escapeCsvCell(getLogEntryPod(entry)),
      escapeCsvCell(msg),
      escapeCsvCell(entry.line),
    ].join(',');
  });
  return [header, ...rows].join('\n');
}
