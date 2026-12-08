import type { Baseline, Span, Trace } from '../types/api';

/**
 * Tempo's search response carries a trace-level duration, but the backend only
 * forwards it when Tempo reports one. When it is absent, derive the duration
 * from the spans we do have so the trace list never shows a bare dash for a
 * trace that clearly took time.
 */
export function traceDurationMs(trace: Trace): number | null {
  if (typeof trace.durationMs === 'number' && trace.durationMs > 0) {
    return trace.durationMs;
  }
  const spans = trace.spans ?? [];
  if (spans.length === 0) return null;

  let minStart = Number.POSITIVE_INFINITY;
  let maxEnd = Number.NEGATIVE_INFINITY;
  for (const span of spans) {
    if (!Number.isFinite(span.startTime)) continue;
    minStart = Math.min(minStart, span.startTime);
    maxEnd = Math.max(maxEnd, span.startTime + (span.duration || 0));
  }
  if (!Number.isFinite(minStart) || !Number.isFinite(maxEnd)) return null;
  return (maxEnd - minStart) / 1_000_000;
}

/** Number of spans actually attached to a search result. */
export function traceSpanCount(trace: Trace): number {
  return trace.spanCount ?? trace.spans?.length ?? 0;
}

/**
 * True when one span recorded a failure — via OTLP status or failure
 * attributes (HTTP 5xx, gRPC non-OK, error=true). Shared by the trace list's
 * error dot and by cascade attribution, so both agree on what "failing" means.
 */
export function isFailingSpan(span: Span): boolean {
  if (
    span.statusCode &&
    span.statusCode !== 'STATUS_CODE_UNSET' &&
    span.statusCode !== '0' &&
    !span.statusCode.includes('OK')
  ) {
    return true;
  }
  const attrs = span.attributes || {};
  if (attrs['error'] === 'true' || attrs['error.type']) return true;
  const httpStatus = parseInt(attrs['http.status_code'] || attrs['http.response.status_code'] || '0', 10);
  if (httpStatus >= 500) return true;
  const grpcCode = attrs['rpc.grpc.status_code'] || attrs['rpc.status_code'] || attrs['rpc.response.status_code'];
  if (grpcCode && grpcCode !== '0' && grpcCode !== 'OK') return true;
  return false;
}

/** True when any span in the trace recorded a failure. */
export function traceHasError(trace: Trace): boolean {
  return (trace.spans ?? []).some(isFailingSpan);
}

/**
 * Absolute start of the trace in epoch nanoseconds, from the earliest span.
 * The trace list has no "when did this happen" column today — this makes one
 * possible without a backend change.
 */
export function traceStartNs(trace: Trace): number | null {
  let minStart = Number.POSITIVE_INFINITY;
  for (const span of trace.spans ?? []) {
    if (!Number.isFinite(span.startTime)) continue;
    minStart = Math.min(minStart, span.startTime);
  }
  return Number.isFinite(minStart) ? minStart : null;
}

export interface CollapsedGap {
  startFrac: number;
  endFrac: number;
  durationNs: number;
}

export interface TimelineLayout {
  mapNsToFrac: (ns: number) => number;
  collapsedGaps: CollapsedGap[];
  totalSkippedNs: number;
}

const GAP_COMPRESSION_THRESHOLD_NS = 500_000_000; // 500 ms

/**
 * Computes a time-to-fraction mapping for the waterfall timeline. When
 * `compress` is true, empty gaps >= 500ms where zero spans are active
 * (e.g. thread-bound trace-ID reuse gaps) are visually collapsed into narrow
 * break bands without dropping any spans.
 */
export function computeTimelineLayout(
  spans: { adjustedStartTime: number; adjustedDuration: number }[],
  minStart: number,
  totalDurationNs: number,
  compress: boolean
): TimelineLayout {
  const linear = (ns: number) => Math.min(1, Math.max(0, (ns - minStart) / totalDurationNs));
  if (!compress || spans.length < 2) {
    return { mapNsToFrac: linear, collapsedGaps: [], totalSkippedNs: 0 };
  }

  const intervals = spans
    .map((s) => ({
      start: Math.max(minStart, s.adjustedStartTime),
      end: Math.max(minStart, s.adjustedStartTime + (s.adjustedDuration > 0 ? s.adjustedDuration : 250_000)),
    }))
    .sort((a, b) => a.start - b.start);

  const merged: { start: number; end: number }[] = [];
  for (const iv of intervals) {
    const last = merged[merged.length - 1];
    if (!last || iv.start > last.end) {
      merged.push({ ...iv });
    } else if (iv.end > last.end) {
      last.end = iv.end;
    }
  }

  const rawGaps: { start: number; end: number; durationNs: number }[] = [];
  for (let i = 1; i < merged.length; i++) {
    const gapStart = merged[i - 1].end;
    const gapEnd = merged[i].start;
    const dur = gapEnd - gapStart;
    if (dur >= GAP_COMPRESSION_THRESHOLD_NS) {
      rawGaps.push({ start: gapStart, end: gapEnd, durationNs: dur });
    }
  }
  if (rawGaps.length === 0) {
    return { mapNsToFrac: linear, collapsedGaps: [], totalSkippedNs: 0 };
  }

  const totalSkippedNs = rawGaps.reduce((acc, g) => acc + g.durationNs, 0);
  const activeTotalNs = Math.max(1_000_000, totalDurationNs - totalSkippedNs);
  const slotNs = Math.max(25_000_000, activeTotalNs * 0.04);

  type Segment = { rawStart: number; rawEnd: number; visStart: number; visEnd: number; isGap: boolean; gapDurNs?: number };
  const segments: Segment[] = [];
  let cursor = minStart;
  let visCursor = 0;

  for (const gap of rawGaps) {
    if (gap.start > cursor) {
      const len = gap.start - cursor;
      segments.push({ rawStart: cursor, rawEnd: gap.start, visStart: visCursor, visEnd: visCursor + len, isGap: false });
      visCursor += len;
    }
    segments.push({
      rawStart: gap.start,
      rawEnd: gap.end,
      visStart: visCursor,
      visEnd: visCursor + slotNs,
      isGap: true,
      gapDurNs: gap.durationNs,
    });
    visCursor += slotNs;
    cursor = gap.end;
  }
  const traceEnd = minStart + totalDurationNs;
  if (traceEnd > cursor) {
    const len = traceEnd - cursor;
    segments.push({ rawStart: cursor, rawEnd: traceEnd, visStart: visCursor, visEnd: visCursor + len, isGap: false });
    visCursor += len;
  }

  const totalVis = Math.max(1, visCursor);
  const collapsedGaps: CollapsedGap[] = segments
    .filter((s) => s.isGap)
    .map((s) => ({
      startFrac: s.visStart / totalVis,
      endFrac: s.visEnd / totalVis,
      durationNs: s.gapDurNs ?? 0,
    }));

  const mapNsToFrac = (ns: number): number => {
    if (ns <= minStart) return 0;
    if (ns >= traceEnd) return 1;
    for (const seg of segments) {
      if (ns >= seg.rawStart && ns <= seg.rawEnd) {
        const rawSpan = Math.max(1, seg.rawEnd - seg.rawStart);
        const t = (ns - seg.rawStart) / rawSpan;
        return Math.min(1, Math.max(0, (seg.visStart + t * (seg.visEnd - seg.visStart)) / totalVis));
      }
    }
    return 1;
  };

  return { mapNsToFrac, collapsedGaps, totalSkippedNs };
}

export interface SpanBaselineMatch {
  p95Ns?: number;
  p50Ns?: number;
  endpoint?: string;
}

export function findSpanBaseline(span: Span, serviceBaselines: Baseline[] | undefined): SpanBaselineMatch | null {
  if (!serviceBaselines || serviceBaselines.length === 0) return null;
  const op = (span.operationName || '').trim().toLowerCase();

  const pickForEndpoint = (epMatch: (ep: string) => boolean): SpanBaselineMatch | null => {
    let p95Ns: number | undefined;
    let p50Ns: number | undefined;
    let matchedEp: string | undefined;
    for (const bl of serviceBaselines) {
      const ep = (bl.endpoint || '/').trim().toLowerCase();
      if (!epMatch(ep)) continue;
      if (bl.metric === 'latency_p95' && bl.value > 0) {
        p95Ns = bl.value * 1_000_000_000;
        matchedEp = bl.endpoint;
      } else if (bl.metric === 'latency_p50' && bl.value > 0) {
        p50Ns = bl.value * 1_000_000_000;
        if (!matchedEp) matchedEp = bl.endpoint;
      }
    }
    if (p95Ns === undefined && p50Ns === undefined) return null;
    return { p95Ns, p50Ns, endpoint: matchedEp };
  };

  if (op) {
    const exact = pickForEndpoint((ep) => ep !== '/' && (ep === op || ep === `/${op}` || op === `/${ep}`));
    if (exact) return exact;

    const opPrefix = op.replace(/\*+$/, '').replace(/\{[^}]+\}/g, '');
    if (opPrefix.length >= 4) {
      const prefixMatch = pickForEndpoint((ep) => ep !== '/' && ep.startsWith(opPrefix));
      if (prefixMatch) return prefixMatch;
    }
  }

  return pickForEndpoint((ep) => ep === '/');
}
