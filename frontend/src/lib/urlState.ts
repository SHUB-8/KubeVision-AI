import type { CustomTimeRange, TabType } from '../context/useApp';

export const VALID_TABS: readonly TabType[] = [
  'topology',
  'services',
  'traces',
  'logs',
  'events',
  'cluster',
  'incidents',
  'settings',
] as const;

export const VALID_TIME_WINDOWS = ['1m', '5m', '15m', '30m', '1h', '6h', '24h'] as const;

export const DNS1123_LABEL = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;
export const MAX_CUSTOM_RANGE_MS = 30 * 86_400_000;

export interface ParsedHashLocation {
  tab: TabType;
  traceId: string | null;
  params: URLSearchParams;
}

function isValidTab(candidate: string): candidate is TabType {
  return (VALID_TABS as readonly string[]).includes(candidate);
}

/** Validates a Kubernetes namespace name or "all". */
export function isValidNamespaceParam(value: string | null): value is string {
  if (!value) return false;
  const trimmed = value.trim();
  return trimmed.length > 0 && trimmed.length <= 63 && DNS1123_LABEL.test(trimmed);
}

/** Validates a preset window identifier. */
export function isValidWindowParam(value: string | null): value is string {
  return Boolean(value && (VALID_TIME_WINDOWS as readonly string[]).includes(value));
}

/** Parses `#/tab?k=v` or `#/trace/<id>?k=v` into route state and query params. */
export function parseHashLocation(hash: string): ParsedHashLocation {
  const withoutHash = hash.replace(/^#\/?/, '');
  const qIndex = withoutHash.indexOf('?');
  const pathPart = qIndex >= 0 ? withoutHash.slice(0, qIndex) : withoutHash;
  const queryPart = qIndex >= 0 ? withoutHash.slice(qIndex + 1) : '';
  const params = new URLSearchParams(queryPart);

  if (pathPart.startsWith('trace/')) {
    let decoded = '';
    try {
      decoded = decodeURIComponent(pathPart.slice(6)).trim();
    } catch {
      decoded = '';
    }
    return {
      tab: 'traces',
      traceId: decoded || null,
      params,
    };
  }

  const normalized = pathPart.replace(/\/+$/, '');
  return {
    tab: isValidTab(normalized) ? normalized : 'topology',
    traceId: null,
    params,
  };
}

/** Formats route state and sorted query parameters back into a `#/...` hash string. */
export function buildHashLocation(options: {
  tab: TabType;
  traceId?: string | null;
  params?: URLSearchParams;
}): string {
  const base = options.traceId
    ? `#/trace/${encodeURIComponent(options.traceId)}`
    : `#/${options.tab}`;
  if (!options.params) return base;

  const sorted = new URLSearchParams();
  const keys = Array.from(new Set(Array.from(options.params.keys()))).sort();
  for (const key of keys) {
    const val = options.params.get(key);
    if (val !== null && val !== '') {
      sorted.set(key, val);
    }
  }
  const qs = sorted.toString();
  return qs ? `${base}?${qs}` : base;
}

/** Reads `start`/`end` Unix seconds bounds from `from`/`to` URL query parameters. */
export function parseCustomRangeParams(params: URLSearchParams): CustomTimeRange | null {
  const rawFrom = params.get('from');
  const rawTo = params.get('to');
  if (!rawFrom || !rawTo) return null;
  const startSec = Number(rawFrom);
  const endSec = Number(rawTo);
  if (!Number.isFinite(startSec) || !Number.isFinite(endSec) || startSec <= 0 || endSec <= startSec) {
    return null;
  }
  const startMs = Math.floor(startSec * 1000);
  const endMs = Math.floor(endSec * 1000);
  if (endMs - startMs > MAX_CUSTOM_RANGE_MS) {
    return null;
  }
  return { startMs, endMs };
}

/** Converts a millisecond CustomTimeRange to Unix-second API bounds. */
export function toEpochSecondsRange(range: CustomTimeRange | null): { start?: number; end?: number } {
  if (!range) return {};
  return {
    start: Math.floor(range.startMs / 1000),
    end: Math.ceil(range.endMs / 1000),
  };
}

/** Formats epoch milliseconds for a native `datetime-local` input (`YYYY-MM-DDTHH:mm`). */
export function formatDateTimeLocalInput(ms: number): string {
  const date = new Date(ms);
  if (Number.isNaN(date.getTime())) return '';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

/** Parses a native `datetime-local` input string to epoch milliseconds. */
export function parseDateTimeLocalInput(value: string): number | null {
  if (!value) return null;
  const parsed = Date.parse(value);
  return Number.isFinite(parsed) ? parsed : null;
}

/** Shifts a time range window by deltaMs while keeping end <= now. */
export function shiftTimeRange(
  startMs: number,
  endMs: number,
  deltaMs: number,
  nowMs: number = Date.now(),
): CustomTimeRange {
  const span = Math.max(60_000, endMs - startMs);
  let nextEnd = endMs + deltaMs;
  if (nextEnd > nowMs) {
    nextEnd = nowMs;
  }
  const nextStart = Math.max(0, nextEnd - span);
  return { startMs: nextStart, endMs: nextEnd };
}

/** Updates one or more keys inside the current hash query string without disturbing the hash route path. */
export function updateHashQueryParams(
  updates: Record<string, string | null | undefined>,
  mode: 'replace' | 'push' = 'replace',
): void {
  if (typeof window === 'undefined') return;
  const parsed = parseHashLocation(window.location.hash || '#/topology');
  const nextParams = new URLSearchParams(parsed.params);
  for (const [key, value] of Object.entries(updates)) {
    if (value === null || value === undefined || value === '') {
      nextParams.delete(key);
    } else {
      nextParams.set(key, value);
    }
  }
  const nextHash = buildHashLocation({
    tab: parsed.tab,
    traceId: parsed.traceId,
    params: nextParams,
  });
  if (window.location.hash === nextHash) return;
  if (mode === 'push') {
    window.history.pushState(null, '', nextHash);
  } else {
    window.history.replaceState(null, '', nextHash);
  }
}
