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
  const code = (span.statusCode || '').trim();
  if (
    code &&
    code !== 'STATUS_CODE_UNSET' &&
    code !== '0' &&
    code !== '1' &&
    code !== 'STATUS_CODE_OK' &&
    !code.includes('OK')
  ) {
    return true;
  }
  const attrs = span.attributes || {};
  if (attrs['error'] === 'true' || attrs['error.type']) return true;
  const httpStatus = parseInt(attrs['http.status_code'] || attrs['http.response.status_code'] || '0', 10);
  if (httpStatus >= 500) return true;
  for (const key of ['rpc.grpc.status_code', 'rpc.status_code', 'rpc.response.status_code']) {
    const val = (attrs[key] || '').trim();
    if (val && val !== '0' && val !== 'OK') return true;
  }
  return false;
}

/** True when any span in the trace recorded a failure. */
export function traceHasError(trace: Trace): boolean {
  return (trace.spans ?? []).some(isFailingSpan);
}

/**
 * Absolute start of the trace in epoch nanoseconds, from the earliest span.
 */
export function traceStartNs(trace: Trace): number | null {
  let minStart = Number.POSITIVE_INFINITY;
  for (const span of trace.spans ?? []) {
    if (!Number.isFinite(span.startTime)) continue;
    minStart = Math.min(minStart, span.startTime);
  }
  return Number.isFinite(minStart) ? minStart : null;
}

export interface SpanIndex {
  spanMap: Map<string, Span>;
  childrenMap: Map<string, Span[]>;
  roots: Span[];
}

/**
 * Indexes a trace's spans into lookup maps and chronologically sorted roots/children.
 */
export function indexTraceSpans(spans: Span[]): SpanIndex {
  const spanMap = new Map<string, Span>();
  const childrenMap = new Map<string, Span[]>();

  for (const span of spans) {
    spanMap.set(span.spanId, span);
    if (span.parentSpanId) {
      const list = childrenMap.get(span.parentSpanId) ?? [];
      list.push(span);
      childrenMap.set(span.parentSpanId, list);
    }
  }

  for (const children of childrenMap.values()) {
    children.sort((a, b) => a.startTime - b.startTime);
  }

  const roots = spans
    .filter((span) => !span.parentSpanId || !spanMap.has(span.parentSpanId))
    .sort((a, b) => a.startTime - b.startTime);

  return { spanMap, childrenMap, roots };
}

/**
 * Jaeger-style clock-skew guard: a child span cannot start before its caller.
 */
export function clampSpanStartNs(startTime: number, parentStart?: number): number {
  if (parentStart !== undefined && startTime < parentStart) {
    return parentStart;
  }
  return startTime;
}

export interface RenderSpanItem {
  span: Span;
  depth: number;
  adjustedStartTime: number;
  adjustedDuration: number;
}

export interface SpanTreeResult {
  hierarchicalSpans: RenderSpanItem[];
  minStart: number;
  maxEnd: number;
  totalDurationNs: number;
  rawWindowNs: number;
  childrenMap: Map<string, Span[]>;
  childrenCount: Map<string, number>;
  rootSpan: Span | null;
}

export function buildSpanTree(trace: Trace): SpanTreeResult {
  const spans = trace.spans ?? [];
  if (spans.length === 0) {
    return {
      hierarchicalSpans: [],
      minStart: 0,
      maxEnd: 1,
      totalDurationNs: 1,
      rawWindowNs: 1,
      childrenMap: new Map(),
      childrenCount: new Map(),
      rootSpan: null,
    };
  }

  const { childrenMap, roots } = indexTraceSpans(spans);
  const result: RenderSpanItem[] = [];
  const visited = new Set<string>();

  let min = spans[0].startTime;
  let max = spans[0].startTime + (spans[0].duration || 250_000);

  const dfs = (current: Span, depth: number, parentStart?: number) => {
    if (visited.has(current.spanId)) return;
    visited.add(current.spanId);

    const adjStart = clampSpanStartNs(current.startTime, parentStart);
    const adjDur = current.duration > 0 ? current.duration : 250_000;

    if (adjStart < min) min = adjStart;
    const end = adjStart + adjDur;
    if (end > max) max = end;

    result.push({
      span: current,
      depth,
      adjustedStartTime: adjStart,
      adjustedDuration: adjDur,
    });

    for (const child of childrenMap.get(current.spanId) ?? []) {
      dfs(child, depth + 1, adjStart);
    }
  };

  for (const root of roots) {
    dfs(root, 0);
  }
  for (const span of spans) {
    if (!visited.has(span.spanId)) {
      dfs(span, 0);
    }
  }

  let rawMinStart = min;
  let rawMaxEnd = max;
  for (const span of spans) {
    rawMinStart = Math.min(rawMinStart, span.startTime);
    rawMaxEnd = Math.max(rawMaxEnd, span.startTime + (span.duration || 0));
  }

  const childrenCount = new Map<string, number>();
  for (const [parent, children] of childrenMap) {
    childrenCount.set(parent, children.length);
  }

  return {
    hierarchicalSpans: result,
    minStart: min,
    maxEnd: max,
    totalDurationNs: Math.max(max - min, 1_000_000),
    rawWindowNs: Math.max(rawMaxEnd - rawMinStart, 1_000_000),
    childrenMap,
    childrenCount,
    rootSpan: roots[0] ?? null,
  };
}

/**
 * Filters waterfall rows for collapsed subtrees with cycle protection.
 */
export function filterVisibleWaterfallRows(
  hierarchicalSpans: RenderSpanItem[],
  childrenMap: Map<string, Span[]>,
  collapsedIds: Set<string>
): RenderSpanItem[] {
  if (collapsedIds.size === 0) return hierarchicalSpans;
  const hidden = new Set<string>();
  const visited = new Set<string>();

  for (const rootId of collapsedIds) {
    visited.add(rootId);
    const stack = [...(childrenMap.get(rootId) ?? [])];
    while (stack.length > 0) {
      const child = stack.pop()!;
      if (child.spanId === rootId || visited.has(child.spanId)) continue;
      visited.add(child.spanId);
      hidden.add(child.spanId);
      const grandchildren = childrenMap.get(child.spanId);
      if (grandchildren) stack.push(...grandchildren);
    }
  }

  return hierarchicalSpans.filter((row) => !hidden.has(row.span.spanId));
}

export interface FlameNode {
  span: Span;
  depth: number;
  leftPct: number;
  widthPct: number;
  selfTimeNs: number;
  lane: number;
  children: FlameNode[];
  parent?: FlameNode;
}

export interface FlameRow {
  nodes: FlameNode[];
  lanes: number;
}

export interface FlameLayout {
  flameRows: FlameRow[];
  windowNs: number;
  traceNs: number;
  nodeMap: Map<string, FlameNode>;
  errorCount: number;
  inferredCount: number;
}

const clamp = (value: number, min: number, max: number) => Math.max(min, Math.min(max, value));

export function buildFlameRows(trace: Trace, zoomRootId: string | null): FlameLayout {
  const spans = trace.spans ?? [];
  if (spans.length === 0) {
    return {
      flameRows: [],
      windowNs: 1,
      traceNs: 1,
      nodeMap: new Map(),
      errorCount: 0,
      inferredCount: 0,
    };
  }

  let minStart = Infinity;
  let maxEnd = -Infinity;
  for (const span of spans) {
    const end = span.startTime + (span.duration || 250_000);
    if (span.startTime < minStart) minStart = span.startTime;
    if (end > maxEnd) maxEnd = end;
  }

  const { spanMap, childrenMap, roots } = indexTraceSpans(spans);
  if (roots.length === 0) roots.push(spans[0]);

  const traceNs = Math.max(1, maxEnd - minStart);
  const zoomSpan = zoomRootId ? spanMap.get(zoomRootId) : undefined;
  const windowStart = zoomSpan ? zoomSpan.startTime : minStart;
  const windowNs = zoomSpan ? Math.max(1, zoomSpan.duration) : traceNs;

  const rows: FlameNode[][] = [];
  const nodeMap = new Map<string, FlameNode>();
  const visited = new Set<string>();
  let errorCount = 0;
  let inferredCount = 0;

  const build = (
    span: Span,
    depth: number,
    parent?: FlameNode,
    parentStart?: number
  ): FlameNode | null => {
    if (visited.has(span.spanId) || depth > 40) return null;
    visited.add(span.spanId);

    const actualDur = Math.max(0, span.duration);
    const visualDur = actualDur > 0 ? actualDur : 250_000;
    const start = clampSpanStartNs(span.startTime, parentStart);
    const parentEnd = start + actualDur;
    const leftPct = clamp(((start - windowStart) / windowNs) * 100, 0, 100);
    const widthPct = clamp((visualDur / windowNs) * 100, 0.2, 100 - leftPct);

    const node: FlameNode = {
      span,
      depth,
      leftPct,
      widthPct,
      selfTimeNs: actualDur,
      lane: 0,
      children: [],
      parent,
    };
    nodeMap.set(span.spanId, node);

    const childIntervals: { start: number; end: number }[] = [];
    for (const child of childrenMap.get(span.spanId) ?? []) {
      const childNode = build(child, depth + 1, node, start);
      if (childNode) {
        node.children.push(childNode);
        const cStart = Math.max(start, clampSpanStartNs(child.startTime, start));
        const cEnd = Math.min(parentEnd, cStart + Math.max(0, child.duration));
        if (cEnd > cStart) {
          childIntervals.push({ start: cStart, end: cEnd });
        }
      }
    }
    let mergedChildNs = 0;
    if (childIntervals.length > 0 && actualDur > 0) {
      childIntervals.sort((a, b) => a.start - b.start);
      let curStart = childIntervals[0].start;
      let curEnd = childIntervals[0].end;
      for (let i = 1; i < childIntervals.length; i++) {
        const iv = childIntervals[i];
        if (iv.start > curEnd) {
          mergedChildNs += curEnd - curStart;
          curStart = iv.start;
          curEnd = iv.end;
        } else if (iv.end > curEnd) {
          curEnd = iv.end;
        }
      }
      mergedChildNs += curEnd - curStart;
    }
    node.selfTimeNs = Math.max(0, actualDur - mergedChildNs);
    if (isFailingSpan(span)) errorCount += 1;
    if (span.parentInferred || span.rpcNameInferred) inferredCount += 1;

    (rows[depth] ??= []).push(node);
    return node;
  };

  if (zoomSpan) build(zoomSpan, 0);
  else for (const root of roots) build(root, 0);

  const flameRows: FlameRow[] = rows.map((row) => {
    const ordered = [...row].sort((a, b) => a.leftPct - b.leftPct || b.widthPct - a.widthPct);
    const laneEnds: number[] = [];
    for (const node of ordered) {
      const end = node.leftPct + node.widthPct;
      let lane = laneEnds.findIndex((laneEnd) => laneEnd <= node.leftPct + 0.001);
      if (lane === -1) {
        lane = laneEnds.length;
        laneEnds.push(end);
      } else {
        laneEnds[lane] = end;
      }
      node.lane = lane;
    }
    return { nodes: ordered, lanes: Math.max(1, laneEnds.length) };
  });

  return { flameRows, windowNs, traceNs, nodeMap, errorCount, inferredCount };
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
 * are visually collapsed into narrow break bands without dropping any spans.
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

export const PROM_MIN_HISTOGRAM_BUCKET_SEC = 0.005;
export const PROM_MIN_HISTOGRAM_BUCKET_NS = PROM_MIN_HISTOGRAM_BUCKET_SEC * 1_000_000_000;

/**
 * Detects when Prometheus `histogram_quantile(0.95, ...)` interpolated inside
 * the unresolved lowest `[0, 5ms]` bucket (`0.95 * 5ms = 4.75ms .. 5.0ms`)
 * rather than measuring sub-millisecond timing. Checking both p50 and p95
 * avoids misclassifying finer custom buckets (`p95 / p50 != 1.9`).
 */
export function isMinBucketQuantileFloor(p95Sec: number | undefined, p50Sec: number | undefined): boolean {
  if (p95Sec === undefined || p50Sec === undefined || p95Sec <= 0 || p50Sec <= 0) {
    return false;
  }
  const minP95 = 0.95 * PROM_MIN_HISTOGRAM_BUCKET_SEC;
  if (p95Sec < minP95 - 1e-6 || p95Sec > PROM_MIN_HISTOGRAM_BUCKET_SEC + 1e-6) {
    return false;
  }
  return Math.abs(p95Sec / p50Sec - 0.95 / 0.5) < 0.02;
}

const HTTP_METHODS = new Set(['GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'HEAD', 'OPTIONS']);

function normalizeSpanKind(span: Span): string {
  const raw = (span.kind || span.attributes?.['span.kind'] || '').trim().toLowerCase();
  return raw.replace(/^span_kind_/, '');
}

function parseEndpointSignature(raw: string): { method: string; segments: string[]; wildcardCount: number } {
  const trimmed = raw.trim();
  const parts = trimmed.split(/\s+/);
  let method = '';
  let pathPart = trimmed;
  if (parts.length >= 2 && HTTP_METHODS.has(parts[0].toUpperCase())) {
    method = parts[0].toUpperCase();
    pathPart = parts.slice(1).join(' ');
  }
  const cleanPath = pathPart.split('?')[0].replace(/^\/+|\/+$/g, '');
  const segments = cleanPath === '' ? [] : cleanPath.split('/').filter(Boolean);
  let wildcardCount = 0;
  for (const seg of segments) {
    if ((seg.startsWith('{') && seg.endsWith('}')) || seg.startsWith(':') || seg === '*') {
      wildcardCount += 1;
    }
  }
  return { method, segments, wildcardCount };
}

function isWildcardSegment(seg: string): boolean {
  return (seg.startsWith('{') && seg.endsWith('}')) || seg.startsWith(':') || seg === '*';
}

function spanOperationCandidates(span: Span): string[] {
  const out: string[] = [];
  const push = (v?: string) => {
    const trimmed = v?.trim();
    if (trimmed && !out.includes(trimmed)) out.push(trimmed);
  };
  push(span.operationName);
  const route = span.attributes?.['http.route'];
  if (route) {
    const method = (span.attributes?.['http.request.method'] || span.attributes?.['http.method'] || '').trim();
    push(method ? `${method} ${route}` : route);
  }
  push(span.attributes?.['rpc.method']);
  return out;
}

export interface SpanBaselineMatch {
  p95Ns?: number;
  p50Ns?: number;
  endpoint?: string;
  isMinBucketFloor?: boolean;
  minBucketCeilingNs?: number;
}

interface BaselineEntry {
  rawEndpoint: string;
  p95Sec?: number;
  p50Sec?: number;
  match: SpanBaselineMatch | null;
}

interface IndexedTemplateEntry {
  entry: BaselineEntry;
  sig: { method: string; segments: string[]; wildcardCount: number };
}

interface IndexedServiceBaselines {
  byEndpoint: Map<string, BaselineEntry>;
  templatesByMethodAndLen: Map<string, IndexedTemplateEntry[]>;
  rootMatch: SpanBaselineMatch | null;
}

const baselineIndexCache = new WeakMap<Baseline[], IndexedServiceBaselines>();

function getIndexedServiceBaselines(serviceBaselines: Baseline[]): IndexedServiceBaselines {
  const cached = baselineIndexCache.get(serviceBaselines);
  if (cached) return cached;

  const byEndpoint = new Map<string, BaselineEntry>();
  for (const bl of serviceBaselines) {
    const rawEndpoint = bl.endpoint || '/';
    const key = rawEndpoint.trim().toLowerCase();
    let group = byEndpoint.get(key);
    if (!group) {
      group = { rawEndpoint, match: null };
      byEndpoint.set(key, group);
    }
    if (bl.metric === 'latency_p95' && bl.value > 0) {
      group.p95Sec = bl.value;
      group.rawEndpoint = bl.endpoint || group.rawEndpoint;
    } else if (bl.metric === 'latency_p50' && bl.value > 0) {
      group.p50Sec = bl.value;
    }
  }

  const templatesByMethodAndLen = new Map<string, IndexedTemplateEntry[]>();
  for (const [epKey, entry] of byEndpoint) {
    if (entry.p95Sec !== undefined || entry.p50Sec !== undefined) {
      const floor = isMinBucketQuantileFloor(entry.p95Sec, entry.p50Sec);
      entry.match = {
        p95Ns: entry.p95Sec !== undefined ? entry.p95Sec * 1_000_000_000 : undefined,
        p50Ns: entry.p50Sec !== undefined ? entry.p50Sec * 1_000_000_000 : undefined,
        endpoint: entry.rawEndpoint,
        isMinBucketFloor: floor,
        minBucketCeilingNs: floor ? PROM_MIN_HISTOGRAM_BUCKET_NS : undefined,
      };
    }
    if (epKey === '/' || !entry.match) continue;
    const epSig = parseEndpointSignature(epKey);
    if (epSig.wildcardCount === 0) continue;
    if (epSig.segments.length === 1 && epSig.segments[0] === '*') continue;
    const bucketKey = `${epSig.method}:${epSig.segments.length}`;
    let bucket = templatesByMethodAndLen.get(bucketKey);
    if (!bucket) {
      bucket = [];
      templatesByMethodAndLen.set(bucketKey, bucket);
    }
    bucket.push({ entry, sig: epSig });
  }

  const indexed: IndexedServiceBaselines = {
    byEndpoint,
    templatesByMethodAndLen,
    rootMatch: byEndpoint.get('/')?.match ?? null,
  };
  baselineIndexCache.set(serviceBaselines, indexed);
  return indexed;
}

export function findSpanBaseline(span: Span, serviceBaselines: Baseline[] | undefined): SpanBaselineMatch | null {
  if (!serviceBaselines || serviceBaselines.length === 0) return null;

  const kind = normalizeSpanKind(span);
  // Internal spans (e.g. Go queue/processing wrappers) do not map to HTTP/RPC endpoint baselines.
  if (kind === 'internal') return null;
  // Client/producer spans must not fall back to the caller service's inbound "/" server baseline.
  const allowServiceRootFallback = kind === '' || kind === 'server' || kind === 'consumer';

  const indexed = getIndexedServiceBaselines(serviceBaselines);
  const candidates = spanOperationCandidates(span);
  for (const cand of candidates) {
    const op = cand.toLowerCase();
    const direct =
      indexed.byEndpoint.get(op) ??
      indexed.byEndpoint.get(`/${op}`) ??
      (op.startsWith('/') ? indexed.byEndpoint.get(op.slice(1)) : undefined);
    if (direct && direct.rawEndpoint !== '/' && direct.match) {
      return direct.match;
    }
  }

  // Template match parameterized HTTP routes such as "GET /product/{id}" vs "GET /product/LS4PSXUNUM".
  for (const cand of candidates) {
    const opSig = parseEndpointSignature(cand);
    const bucket = indexed.templatesByMethodAndLen.get(`${opSig.method}:${opSig.segments.length}`);
    if (!bucket) continue;

    let bestEntry: BaselineEntry | undefined;
    let bestWildcards = Number.POSITIVE_INFINITY;

    for (const { entry, sig: epSig } of bucket) {
      let matches = true;
      for (let i = 0; i < epSig.segments.length; i += 1) {
        const epSeg = epSig.segments[i];
        const opSeg = opSig.segments[i];
        if (!isWildcardSegment(epSeg) && opSeg !== '*' && epSeg.toLowerCase() !== opSeg.toLowerCase()) {
          matches = false;
          break;
        }
      }
      if (matches && epSig.wildcardCount < bestWildcards && entry.match) {
        bestWildcards = epSig.wildcardCount;
        bestEntry = entry;
      }
    }
    if (bestEntry?.match) {
      return bestEntry.match;
    }
  }

  return allowServiceRootFallback ? indexed.rootMatch : null;
}

export interface SpanBaselineOverlay {
  endpoint: string;
  p95Ns: number;
  p50Ns?: number;
  isMinBucketFloor: boolean;
  /** Comparison threshold: 5ms ceiling for unresolved min-bucket floors, else p95Ns. */
  thresholdNs: number;
  ratio: number;
  /** True when adjustedStartTime + thresholdNs lands within the trace timeline bounds. */
  inTraceWindow: boolean;
  /** Timeline percentage inside the current zoom window, or null when off-chart/unresolved. */
  markerPercent: number | null;
}

export function computeSpanBaselineOverlay(
  span: Span,
  adjustedStartTime: number,
  minStart: number,
  totalDurationNs: number,
  effStart: number,
  viewDenom: number,
  mapNsToFrac: (ns: number) => number,
  serviceBaselines: Baseline[] | undefined,
  precomputedMatch?: SpanBaselineMatch | null
): SpanBaselineOverlay | null {
  const match = precomputedMatch !== undefined ? precomputedMatch : findSpanBaseline(span, serviceBaselines);
  if (!match?.p95Ns || match.p95Ns <= 0) return null;

  const isMinBucketFloor = Boolean(match.isMinBucketFloor);
  const thresholdNs = isMinBucketFloor ? (match.minBucketCeilingNs ?? PROM_MIN_HISTOGRAM_BUCKET_NS) : match.p95Ns;
  const ratio = span.duration / thresholdNs;
  const targetNs = adjustedStartTime + thresholdNs;
  const traceEnd = minStart + totalDurationNs;
  const inTraceWindow = targetNs >= minStart && targetNs <= traceEnd;

  // Sub-5ms Prometheus histograms interpolate [0, 5ms] to ~4.75ms regardless of whether
  // real latency was 0.05ms or 4ms. Only render a vertical marker when the span actually
  // crosses the 5ms bucket ceiling, or when P95 itself is resolved outside that floor.
  let markerPercent: number | null = null;
  if (inTraceWindow && (!isMinBucketFloor || span.duration > thresholdNs)) {
    const frac = mapNsToFrac(targetNs);
    const pct = ((frac - effStart) / viewDenom) * 100;
    if (pct >= 0 && pct <= 100) {
      markerPercent = pct;
    }
  }

  return {
    endpoint: match.endpoint || '/',
    p95Ns: match.p95Ns,
    p50Ns: match.p50Ns,
    isMinBucketFloor,
    thresholdNs,
    ratio,
    inTraceWindow,
    markerPercent,
  };
}
