import React, { useState, useMemo, useRef, useCallback, useEffect } from 'react';
import { Baseline, Trace, Span } from '../../types/api';
import { SpanDetail } from './SpanDetail';
import { TraceLogsPanel } from './TraceLogsPanel';
import { TraceFlameGraph } from './TraceFlameGraph';
import { api } from '../../services/api';
import { useApp } from '../../context/useApp';
import { formatNs, formatAge } from '../../lib/format';
import { serviceStep, serviceBarTextClass, serviceBarSecondaryTextClass } from '../../lib/serviceColor';
import { IconButton } from '../common/IconButton';
import {
  traceStartNs,
  isFailingSpan,
  computeTimelineLayout,
  computeSpanBaselineOverlay,
  findSpanBaseline,
  buildSpanTree,
  filterVisibleWaterfallRows,
} from '../../lib/trace';
import { analyzeCascade } from '../../lib/cascade';
import {
  ArrowLeft,
  Copy,
  Check,
  ChevronRight,
  ChevronDown,
  Terminal,
  Flame,
  AlertTriangle,
} from 'lucide-react';

interface TraceWaterfallProps {
  trace: Trace;
  onBack: () => void;
}

// Service identity is an ordinal step in one hue, not a categorical color:
// a service keeps its step in the rows and the minimap, and the ramp cannot be
// mistaken for a status (those stay rose/amber/emerald). Class names are
// literal strings so Tailwind's JIT can see every utility it must emit.
//
// The step is free to get dark for the *fill* (a 14px bar needs no text
// contrast), but the 10px chip label must stay readable: steps 5-8 drop below
// 4.5:1 on paper, so their label is pinned to step 4 while the chip's fill and
// border keep the service's real step.
const SERVICE_STEPS = [
  { bar: 'bg-seq-1', chip: 'bg-seq-1/10 border-seq-1/40 text-seq-1' },
  { bar: 'bg-seq-2', chip: 'bg-seq-2/10 border-seq-2/40 text-seq-2' },
  { bar: 'bg-seq-3', chip: 'bg-seq-3/10 border-seq-3/40 text-seq-3' },
  { bar: 'bg-seq-4', chip: 'bg-seq-4/10 border-seq-4/40 text-seq-4' },
  { bar: 'bg-seq-5', chip: 'bg-seq-5/10 border-seq-5/40 text-seq-4' },
  { bar: 'bg-seq-6', chip: 'bg-seq-6/10 border-seq-6/40 text-seq-4' },
  { bar: 'bg-seq-7', chip: 'bg-seq-7/10 border-seq-7/40 text-seq-4' },
  { bar: 'bg-seq-8', chip: 'bg-seq-8/10 border-seq-8/40 text-seq-4' },
];

// No service name means no identity to encode — stay neutral rather than
// assigning a step that would imply a real service.
const NEUTRAL_STEP = {
  bar: 'bg-slate-400',
  chip: 'bg-slate-500/10 border-slate-500/30 text-slate-300',
};

function getServiceColor(name: string) {
  // Shared with the flame graph, so a service keeps its step across layouts.
  const step = serviceStep(name);
  const base = step === 0 ? NEUTRAL_STEP : SERVICE_STEPS[step - 1];
  return {
    ...base,
    step,
    barText: serviceBarTextClass(step),
    barSecondaryText: serviceBarSecondaryTextClass(step),
  };
}

/** A visible [start, end] window over the trace, as fractions of the full duration. */
interface ViewRange {
  start: number;
  end: number;
}

const FULL_VIEW: ViewRange = { start: 0, end: 1 };
const clamp01 = (v: number) => Math.min(1, Math.max(0, v));

// Axis tick labels: keep precision below 10 ms, whole ms above.
const axisLabel = (ms: number) => `${ms < 10 ? ms.toFixed(1) : Math.round(ms)} ms`;

export const TraceWaterfall: React.FC<TraceWaterfallProps> = ({ trace, onBack }) => {
  const { activeNamespace, timeWindow } = useApp();
  const [selectedSpan, setSelectedSpan] = useState<Span | null>(null);
  const [copied, setCopied] = useState(false);
  const [showRelatedLogs, setShowRelatedLogs] = useState(false);
  const [traceLayout, setTraceLayout] = useState<'waterfall' | 'flamegraph'>('waterfall');
  const [view, setView] = useState<ViewRange | null>(null);
  const [collapsedIds, setCollapsedIds] = useState<Set<string>>(new Set());
  const [showBaselines, setShowBaselines] = useState(true);
  const [compressGaps, setCompressGaps] = useState(true);
  const [baselinesByService, setBaselinesByService] = useState<Record<string, Baseline[]>>({});

  useEffect(() => {
    let active = true;
    const services = Array.from(
      new Set(
        (trace.spans ?? [])
          .map((s) => s.serviceName)
          .filter((name) => Boolean(name) && name !== 'unknown')
      )
    );
    if (services.length === 0) return;

    Promise.allSettled(
      services.map(async (svc) => [svc, await api.getBaselines(svc, activeNamespace || undefined, timeWindow)] as const)
    ).then((results) => {
      if (!active) return;
      const next: Record<string, Baseline[]> = {};
      for (const r of results) {
        if (r.status === 'fulfilled') {
          const [svc, items] = r.value;
          if (items.length > 0) next[svc] = items;
        }
      }
      setBaselinesByService(next);
    });
    return () => {
      active = false;
    };
  }, [trace.traceId, trace.spans, activeNamespace, timeWindow]);

  const stripRef = useRef<HTMLDivElement>(null);
  const dragState = useRef<{
    mode: 'pan' | 'resizeL' | 'resizeR';
    startX: number;
    orig: ViewRange;
  } | null>(null);

  const copyTraceId = () => {
    navigator.clipboard?.writeText(trace.traceId)?.catch(() => {});
    setCopied(true);
    setTimeout(() => setCopied(false), 2000);
  };

  // Build parent-child tree hierarchy, chronological DFS ordering & Clock Skew Adjustment
  const { hierarchicalSpans, minStart, totalDurationNs, rawWindowNs, childrenMap, childrenCount, rootSpan } = useMemo(
    () => buildSpanTree(trace),
    [trace]
  );

  // Rows currently visible under the collapsed-subtree state with parent cycle protection.
  const visibleRows = useMemo(
    () => filterVisibleWaterfallRows(hierarchicalSpans, childrenMap, collapsedIds),
    [hierarchicalSpans, childrenMap, collapsedIds]
  );

  // Header duration = the recorded window (earliest span start to latest span
  // end), NOT the adjusted layout extent: async fire-and-forget spans can
  // outlive their callers by seconds and that time is real.
  const totalDurationMs = (rawWindowNs / 1_000_000).toFixed(1);
  const startNs = traceStartNs(trace);
  // Cascading failures: which span recorded the failure, and which spans only
  // inherited it. Shared with the flame graph so both views agree.
  const cascade = useMemo(() => analyzeCascade(trace), [trace]);
  const cascadeOrigin = cascade.origin;
  // The detail API returns spans only, so the trace-level names are often
  // absent; fall back to what the root span recorded before showing a bare
  // "Trace" title with no service chip.
  const detailTitle = trace.rootTraceName || rootSpan?.operationName || 'Trace';
  const detailService = trace.rootServiceName || rootSpan?.serviceName;
  const eff = view ?? FULL_VIEW;
  const viewDenom = eff.end - eff.start;
  const windowMs = viewDenom * totalDurationNs / 1_000_000;
  const hasAnyBaselines = Object.keys(baselinesByService).length > 0;

  // Pre-match baselines per span so panning/zooming never repeats endpoint lookups.
  const spanBaselineMatches = useMemo(() => {
    const map = new Map<string, ReturnType<typeof findSpanBaseline>>();
    if (!hasAnyBaselines) return map;
    for (const { span } of hierarchicalSpans) {
      map.set(span.spanId, findSpanBaseline(span, baselinesByService[span.serviceName]));
    }
    return map;
  }, [hierarchicalSpans, baselinesByService, hasAnyBaselines]);

  // Detect >=500ms empty gaps across visible spans for optional time-axis compression.
  const rawTimeline = useMemo(
    () => computeTimelineLayout(visibleRows, minStart, totalDurationNs, compressGaps),
    [visibleRows, minStart, totalDurationNs, compressGaps]
  );
  const uncompTimeline = useMemo(
    () => computeTimelineLayout(visibleRows, minStart, totalDurationNs, true),
    [visibleRows, minStart, totalDurationNs]
  );
  const hasCollapsibleGaps = uncompTimeline.collapsedGaps.length > 0;

  const toggleCollapse = useCallback((spanId: string) => {
    setCollapsedIds((prev) => {
      const next = new Set(prev);
      if (next.has(spanId)) next.delete(spanId);
      else next.add(spanId);
      return next;
    });
  }, []);

  // Overview strip drag: pan with the window body, resize from either edge.
  const beginDrag = (mode: 'pan' | 'resizeL' | 'resizeR') => (e: React.PointerEvent) => {
    e.stopPropagation();
    e.preventDefault();
    (e.currentTarget as HTMLElement).setPointerCapture?.(e.pointerId);
    dragState.current = { mode, startX: e.clientX, orig: view ?? FULL_VIEW };
  };

  const onDragMove = (e: React.PointerEvent) => {
    const st = dragState.current;
    if (!st || !stripRef.current) return;
    const rect = stripRef.current.getBoundingClientRect();
    const dFrac = (e.clientX - st.startX) / Math.max(1, rect.width);
    const range = st.orig.end - st.orig.start;
    if (st.mode === 'pan') {
      let start = clamp01(st.orig.start + dFrac);
      let end = start + range;
      if (end > 1) { end = 1; start = 1 - range; }
      setView({ start, end });
    } else if (st.mode === 'resizeL') {
      setView({ start: clamp01(Math.min(st.orig.start + dFrac, st.orig.end - 0.02)), end: st.orig.end });
    } else {
      setView({ start: st.orig.start, end: clamp01(Math.max(st.orig.end + dFrac, st.orig.start + 0.02)) });
    }
  };

  const endDrag = () => {
    dragState.current = null;
  };

  const zoomView = useCallback((factor: number) => {
    setView((prev) => {
      const cur = prev ?? FULL_VIEW;
      const curSpan = cur.end - cur.start;
      const center = (cur.start + cur.end) / 2;
      const nextSpan = Math.min(1, Math.max(0.02, curSpan * factor));
      if (nextSpan >= 0.999) return null;
      let start = clamp01(center - nextSpan / 2);
      let end = start + nextSpan;
      if (end > 1) {
        end = 1;
        start = Math.max(0, 1 - nextSpan);
      }
      return { start, end };
    });
  }, []);

  const panView = useCallback((dir: -1 | 1) => {
    setView((prev) => {
      if (!prev) return prev;
      const span = prev.end - prev.start;
      const step = Math.max(0.04, span * 0.25) * dir;
      let start = clamp01(prev.start + step);
      let end = start + span;
      if (end > 1) {
        end = 1;
        start = Math.max(0, 1 - span);
      }
      return { start, end };
    });
  }, []);

  const onOverviewKeyDown = useCallback(
    (e: React.KeyboardEvent) => {
      if (e.key === 'ArrowLeft') {
        e.preventDefault();
        panView(-1);
      } else if (e.key === 'ArrowRight') {
        e.preventDefault();
        panView(1);
      } else if (e.key === '+' || e.key === '=') {
        e.preventDefault();
        zoomView(0.65);
      } else if (e.key === '-' || e.key === '_') {
        e.preventDefault();
        zoomView(1.5);
      } else if (e.key === '0' || e.key === 'Home') {
        e.preventDefault();
        setView(null);
      }
    },
    [panView, zoomView],
  );

  return (
    <div className="space-y-6">
      {/* Top Navigation & Trace Overview Header */}
      <div className="flex flex-col md:flex-row md:items-center justify-between gap-4 p-5 rounded-md bg-slate-900/80 border border-slate-800">
        <div className="flex items-start gap-4">
          <IconButton
            onClick={onBack}
            label="Back to trace list"
            className="p-2 bg-slate-800 hover:bg-slate-700 text-slate-300 hover:text-white border border-[var(--color-control-border)]"
          >
            <ArrowLeft className="w-5 h-5" aria-hidden="true" />
          </IconButton>

          <div>
            <div className="flex items-center gap-2.5 flex-wrap">
              <h2 className="text-base font-bold text-slate-100 tracking-tight">
                {detailTitle}
              </h2>
              {detailService && (
                <span className="px-2 py-0.5 rounded text-xs font-mono font-semibold bg-cyan-500/10 text-cyan-400 border border-cyan-500/20">
                  {detailService}
                </span>
              )}
            </div>

            <div className="flex items-center gap-2 mt-1 text-xs font-mono text-slate-400">
              <span>Trace ID:</span>
              <span className="text-slate-300 truncate max-w-xs">{trace.traceId}</span>
              <IconButton
                onClick={copyTraceId}
                label="Copy trace ID"
                className="p-1 text-slate-400 hover:text-cyan-400 hover:bg-slate-800"
              >
                {copied ? <Check className="w-3.5 h-3.5 text-emerald-400" aria-hidden="true" /> : <Copy className="w-3.5 h-3.5" aria-hidden="true" />}
              </IconButton>
              <span role="status" aria-live="polite" className="sr-only">
                {copied ? 'Copied trace ID to clipboard' : ''}
              </span>
            </div>

            {/* Cascade summary. Logs cannot answer "who caused this": the victim
                usually returns the failure without logging it. The trace can. */}
            {cascadeOrigin && cascade.chain.length > 0 && (
              <button
                onClick={() => setSelectedSpan(cascadeOrigin)}
                className="mt-2 inline-flex max-w-full items-center gap-1.5 rounded-sm border border-rose-500/30 bg-rose-500/10 px-2 py-1 text-[10px] font-mono text-rose-300 hover:border-rose-500/50 hover:text-rose-200 transition-colors"
                title={`${cascade.failingCount} failing span${cascade.failingCount === 1 ? '' : 's'}. Failure recorded on ${cascadeOrigin.serviceName} / ${cascadeOrigin.operationName}${
                  cascadeOrigin.statusMessage ? ` — ${cascadeOrigin.statusMessage}` : ''
                }`}
              >
                <AlertTriangle className="w-3 h-3 shrink-0" />
                <span className="truncate">
                  {cascade.chain.map((step) => step.service).join(' → ')}
                </span>
                <span className="shrink-0 text-rose-300/70">
                  {cascade.failingCount} failing
                </span>
              </button>
            )}
          </div>
        </div>

        {/* Stats summary */}
        <div className="flex items-center gap-6 font-mono text-xs border-t md:border-t-0 md:border-l border-slate-800 pt-3 md:pt-0 md:pl-6">
          {startNs !== null && (
            <div title={new Date(startNs / 1_000_000).toLocaleString()}>
              <span className="text-[10px] text-slate-400 uppercase tracking-wider block">Started</span>
              <span className="text-sm font-semibold text-slate-200">
                {formatAge(startNs / 1_000_000)} ago
              </span>
            </div>
          )}
          <div>
            <span className="text-[10px] text-slate-400 uppercase tracking-wider block">Duration</span>
            <span className="text-base font-bold text-cyan-300">{totalDurationMs} ms</span>
          </div>
          <div>
            <span className="text-[10px] text-slate-400 uppercase tracking-wider block">Spans</span>
            <span className="text-base font-bold text-slate-200">{trace.spans?.length || 0}</span>
          </div>
          {/* View mode toggle: Waterfall vs Flame Graph */}
          <div className="flex items-center rounded-md border border-slate-700 overflow-hidden" role="group" aria-label="Trace view layout">
            <button
              type="button"
              onClick={() => setTraceLayout('waterfall')}
              aria-pressed={traceLayout === 'waterfall'}
              className={`px-2.5 py-1.5 min-h-[24px] text-[11px] font-medium transition ${
                traceLayout === 'waterfall'
                  ? 'bg-cyan-500/15 text-cyan-300'
                  : 'bg-slate-800/80 text-slate-400 hover:text-slate-200'
              }`}
            >
              Waterfall
            </button>
            <button
              type="button"
              onClick={() => setTraceLayout('flamegraph')}
              aria-pressed={traceLayout === 'flamegraph'}
              className={`flex items-center gap-1 px-2.5 py-1.5 min-h-[24px] text-[11px] font-medium transition ${
                traceLayout === 'flamegraph'
                  ? 'bg-cyan-500/15 text-cyan-300'
                  : 'bg-slate-800/80 text-slate-400 hover:text-slate-200'
              }`}
            >
              <Flame className="w-3 h-3 text-amber-400" />
              <span>Flame Graph</span>
            </button>
          </div>

          <button
            type="button"
            onClick={() => setShowRelatedLogs(true)}
            className="flex items-center gap-1.5 px-2.5 py-1.5 min-h-[24px] rounded-md bg-slate-800/80 hover:bg-slate-700 border border-slate-700 text-[11px] font-medium text-slate-300 hover:text-white transition"
            title="Logs emitted by every service in this trace, around its time window"
          >
            <Terminal className="w-3.5 h-3.5 text-emerald-400" />
            <span>Related logs</span>
          </button>
        </div>
      </div>

      {traceLayout === 'flamegraph' ? (
        <TraceFlameGraph
          trace={trace}
          cascade={cascade}
          selectedSpanId={selectedSpan?.spanId}
          onSelectSpan={(span) => setSelectedSpan(span)}
        />
      ) : (
        /* Waterfall Gantt Chart Container */
        <div className="rounded-md border border-slate-800 bg-slate-900/60 overflow-hidden">
        {/* Sticky header: overview strip (drag to zoom / pan) + time axis */}
        <div className="sticky top-0 z-10 bg-slate-900 border-b border-slate-800">
          {/* Overview strip — Jaeger-style: drag window to pan, edges to zoom, or use keyboard/buttons */}
          <div
            ref={stripRef}
            tabIndex={0}
            role="region"
            aria-label="Trace timeline overview zoom and pan. Use Left and Right arrows to pan, plus and minus to zoom, 0 to reset."
            onKeyDown={onOverviewKeyDown}
            onPointerMove={onDragMove}
            onPointerUp={endDrag}
            onPointerLeave={endDrag}
            onDoubleClick={() => setView(null)}
            className="relative h-10 mx-3 mt-2 rounded-sm bg-slate-950/60 border border-slate-800 select-none touch-none cursor-grab"
            title="Drag the window to pan, drag its edges to zoom, or focus and use +/- and arrow keys. Double-click to reset."
          >
            {/* Full-trace density minimap */}
            {hierarchicalSpans.map(({ span, adjustedStartTime, adjustedDuration }, idx) => {
              const f0 = rawTimeline.mapNsToFrac(adjustedStartTime);
              const f1 = rawTimeline.mapNsToFrac(
                adjustedStartTime + (adjustedDuration > 0 ? adjustedDuration : 250_000)
              );
              const sColor = getServiceColor(span.serviceName);
              const rows = hierarchicalSpans.length;
              const rowH = 36 / rows;
              return (
                <div
                  key={span.spanId || idx}
                  className={`absolute rounded-[1px] ${rowH < 2 ? 'opacity-80' : ''} ${
                    isFailingSpan(span)
                      ? cascade.roles.get(span.spanId) === 'propagated'
                        ? 'bg-rose-500/40'
                        : 'bg-rose-500'
                      : sColor.bar
                  }`}
                  style={{
                    left: `${f0 * 100}%`,
                    width: `${Math.max(0.4, (f1 - f0) * 100)}%`,
                    top: `${idx * rowH}px`,
                    height: `${Math.max(1, rowH - 1)}px`,
                  }}
                />
              );
            })}

            {/* Draggable view window */}
            <div
              onPointerDown={beginDrag('pan')}
              className="absolute top-0 bottom-0 bg-cyan-400/10 border-x-2 border-cyan-400 cursor-grab active:cursor-grabbing"
              style={{ left: `${eff.start * 100}%`, width: `${viewDenom * 100}%` }}
            >
              <div
                onPointerDown={beginDrag('resizeL')}
                className="absolute -left-1 top-0 bottom-0 w-2 cursor-ew-resize"
              />
              <div
                onPointerDown={beginDrag('resizeR')}
                className="absolute -right-1 top-0 bottom-0 w-2 cursor-ew-resize"
              />
            </div>

            {view && (
              <span className="sr-only">
                Showing {Math.round(eff.start * 100)}% to {Math.round(eff.end * 100)}% of trace timeline
              </span>
            )}
          </div>

          {/* Waterfall Header Axis — sticky so the time scale stays visible on long traces */}
          <div className="grid grid-cols-12 gap-2 p-3 text-[11px] font-mono text-slate-400 select-none">
            <div className="col-span-5 font-semibold">SPAN HIERARCHY &amp; OPERATION</div>
            <div className="col-span-7 flex justify-between pr-4">
              {rawTimeline.collapsedGaps.length > 0 ? (
                <>
                  <span>0 ms</span>
                  <span className="text-amber-300/90">
                    timeline compressed ({formatNs(rawTimeline.totalSkippedNs)} idle collapsed)
                  </span>
                  <span>{axisLabel(totalDurationNs / 1_000_000)}</span>
                </>
              ) : (
                [0, 0.25, 0.5, 0.75, 1].map((f) => (
                  <span key={f}>{axisLabel(eff.start * (totalDurationNs / 1_000_000) + f * windowMs)}</span>
                ))
              )}
            </div>
          </div>
          {/* Compact legend & overlay toggles */}
          <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 text-[10px] font-mono text-slate-400 border-t border-slate-800/60">
            <div className="flex items-center gap-4">
              <span
                className="flex items-center gap-1.5"
                title="Amber marker = value recovered by KubeVision (parent link or RPC method), inferred from the paired span — not observed on the wire."
              >
                <span className="inline-block w-2 h-2 rounded-full bg-amber-400 shrink-0" />
                <span>inferred</span>
              </span>
              {hasAnyBaselines && (
                <span
                  className="flex items-center gap-1.5"
                  title="Dashed cyan marker shows that endpoint's BadgerDB P95 baseline when it falls inside this trace window (skipped for spans <= 5 ms min-bucket floor and off-chart P95s)."
                >
                  <span className="inline-block w-0.5 h-3 border-l border-dashed border-cyan-300 shrink-0" />
                  <span>baseline p95</span>
                </span>
              )}
            </div>

            <div className="flex flex-wrap items-center gap-2">
              <div className="flex items-center gap-1" role="group" aria-label="Timeline zoom and pan controls">
                <button
                  type="button"
                  onClick={() => panView(-1)}
                  disabled={!view || eff.start <= 0}
                  aria-label="Pan timeline left"
                  title="Pan timeline left"
                  className="min-w-[24px] min-h-[24px] px-1.5 rounded-sm border border-slate-700 bg-slate-800/80 text-slate-300 hover:text-white disabled:opacity-40 disabled:cursor-not-allowed"
                >
                  ‹
                </button>
                <button
                  type="button"
                  onClick={() => panView(1)}
                  disabled={!view || eff.end >= 1}
                  aria-label="Pan timeline right"
                  title="Pan timeline right"
                  className="min-w-[24px] min-h-[24px] px-1.5 rounded-sm border border-slate-700 bg-slate-800/80 text-slate-300 hover:text-white disabled:opacity-40 disabled:cursor-not-allowed"
                >
                  ›
                </button>
                <button
                  type="button"
                  onClick={() => zoomView(1.5)}
                  disabled={!view}
                  aria-label="Zoom out timeline"
                  title="Zoom out timeline"
                  className="min-w-[24px] min-h-[24px] px-1.5 rounded-sm border border-slate-700 bg-slate-800/80 text-slate-300 hover:text-white disabled:opacity-40 disabled:cursor-not-allowed"
                >
                  −
                </button>
                <button
                  type="button"
                  onClick={() => zoomView(0.65)}
                  disabled={viewDenom <= 0.025}
                  aria-label="Zoom in timeline"
                  title="Zoom in timeline"
                  className="min-w-[24px] min-h-[24px] px-1.5 rounded-sm border border-slate-700 bg-slate-800/80 text-slate-300 hover:text-white disabled:opacity-40 disabled:cursor-not-allowed"
                >
                  +
                </button>
                {view && (
                  <button
                    type="button"
                    onClick={() => setView(null)}
                    aria-label="Reset timeline zoom"
                    className="min-h-[24px] px-2 rounded-sm border border-cyan-500/40 bg-cyan-500/10 text-cyan-300 hover:text-white"
                  >
                    Reset
                  </button>
                )}
              </div>
              {hasCollapsibleGaps && (
                <button
                  type="button"
                  onClick={() => setCompressGaps((v) => !v)}
                  aria-pressed={compressGaps}
                  className={`px-2 py-0.5 min-h-[24px] rounded-sm border transition-colors ${
                    compressGaps
                      ? 'border-amber-500/40 bg-amber-500/10 text-amber-300'
                      : 'border-slate-700 bg-slate-800/80 text-slate-400 hover:text-slate-200'
                  }`}
                  title="Visually collapse empty idle gaps >= 500ms without hiding any spans"
                >
                  {compressGaps ? `Gaps compressed (${formatNs(uncompTimeline.totalSkippedNs)})` : `Compress ${uncompTimeline.collapsedGaps.length} idle gap(s)`}
                </button>
              )}
              {hasAnyBaselines && (
                <button
                  type="button"
                  onClick={() => setShowBaselines((v) => !v)}
                  aria-pressed={showBaselines}
                  className={`px-2 py-0.5 min-h-[24px] rounded-sm border transition-colors ${
                    showBaselines
                      ? 'border-cyan-500/40 bg-cyan-500/10 text-cyan-300'
                      : 'border-slate-700 bg-slate-800/80 text-slate-400 hover:text-slate-200'
                  }`}
                  title="Overlay historical BadgerDB P95 latency baselines onto span bars"
                >
                  {showBaselines ? 'Baselines: On' : 'Baselines: Off'}
                </button>
              )}
            </div>
          </div>
        </div>

        {/* Spans List */}
        <div className="divide-y divide-slate-800/50">
          {visibleRows.length > 0 ? (
            visibleRows.map(({ span, depth, adjustedStartTime, adjustedDuration }, idx) => {
              const spanDur = adjustedDuration > 0 ? adjustedDuration : 250_000;
              // Fractions of the FULL trace (compressed if >=500ms gaps active), then mapped into the view window.
              const f0 = rawTimeline.mapNsToFrac(adjustedStartTime);
              const f1 = rawTimeline.mapNsToFrac(adjustedStartTime + spanDur);
              const leftPercent = clamp01((f0 - eff.start) / viewDenom) * 100;
              const rightPercent = clamp01((f1 - eff.start) / viewDenom) * 100;
              const widthPercent = rightPercent - leftPercent;
              const baselineOverlay = showBaselines
                ? computeSpanBaselineOverlay(
                    span,
                    adjustedStartTime,
                    minStart,
                    totalDurationNs,
                    eff.start,
                    viewDenom,
                    rawTimeline.mapNsToFrac,
                    baselinesByService[span.serviceName],
                    spanBaselineMatches.get(span.spanId) ?? null
                  )
                : null;
              const baselineMarkerPercent = baselineOverlay?.markerPercent ?? null;
              const p95Ratio = baselineOverlay?.ratio;
              const baselineDurationTitle = baselineOverlay
                ? baselineOverlay.isMinBucketFloor
                  ? `${formatNs(span.duration)} · Baseline P95 (${baselineOverlay.endpoint}): ≤ ${formatNs(baselineOverlay.thresholdNs)} (5 ms min bucket)`
                  : `${formatNs(span.duration)} · Baseline P95 (${baselineOverlay.endpoint}): ${formatNs(baselineOverlay.p95Ns)}${
                      baselineOverlay.inTraceWindow ? '' : ' (beyond trace window)'
                    }`
                : undefined;
              const sColor = getServiceColor(span.serviceName);
              const isError = isFailingSpan(span);
              // Only the span where the failure started gets full rose; the
              // spans that inherited it stay visible but subordinate.
              const errorFill =
                cascade.roles.get(span.spanId) === 'propagated'
                  ? 'bg-rose-600/45 border border-rose-400/50'
                  : 'bg-rose-600 kv-striped-error';
              const insideBarTextClass = isError ? 'text-white font-medium' : sColor.barText;
              const insideBarSecondaryClass = isError ? 'text-rose-100/90' : sColor.barSecondaryText;
              const isSelected = selectedSpan?.spanId === span.spanId;
              const nChildren = childrenCount.get(span.spanId) || 0;
              const isCollapsed = collapsedIds.has(span.spanId);

              // Duration label placement: after the bar when there is room,
              // inside the bar when it ends near the axis edge (always true
              // for the root span), or before the bar start when the bar is
              // too narrow to hold the text.
              const endPercent = leftPercent + widthPercent;
              const inView = widthPercent > 0.05;
              const labelAfter = endPercent <= 80;
              const labelInside = !labelAfter && widthPercent >= 12;
              const showInlineBaseline =
                baselineOverlay !== null &&
                (labelAfter || (labelInside && widthPercent >= 28) || (!labelInside && leftPercent >= 25));

              return (
                <div
                  key={`${span.spanId || 'span'}-${idx}`}
                  className={`grid grid-cols-12 gap-2 p-2.5 items-center transition text-xs font-mono group ${
                    isSelected ? 'bg-slate-800/70' : 'hover:bg-slate-800/40'
                  }`}
                >
                  {/* Left Column: Service & Operation with tree indentation */}
                  <div
                    className="col-span-5 flex items-center gap-1.5 overflow-hidden pr-2"
                    style={{ paddingLeft: `min(${Math.min(depth * 1.15, 10)}em, 24%)` }}
                  >
                    {nChildren > 0 ? (
                      <button
                        type="button"
                        onClick={() => toggleCollapse(span.spanId)}
                        aria-expanded={!isCollapsed}
                        aria-label={`${isCollapsed ? 'Expand' : 'Collapse'} ${nChildren} child ${nChildren === 1 ? 'span' : 'spans'} under ${span.serviceName} ${span.operationName}`}
                        className="min-w-[24px] min-h-[24px] inline-flex items-center justify-center rounded-sm text-slate-400 hover:text-cyan-300 hover:bg-slate-800 shrink-0"
                        title={isCollapsed ? 'Expand children' : 'Collapse children'}
                      >
                        {isCollapsed ? (
                          <ChevronRight className="w-3.5 h-3.5" />
                        ) : (
                          <ChevronDown className="w-3.5 h-3.5" />
                        )}
                      </button>
                    ) : (
                      <span className="w-6 shrink-0 text-center text-slate-700 select-none" aria-hidden="true">·</span>
                    )}
                    <button
                      type="button"
                      onClick={() => setSelectedSpan(span)}
                      aria-pressed={isSelected}
                      aria-label={`Inspect span ${span.serviceName} ${span.operationName}, duration ${formatNs(span.duration)}${isError ? ', error' : ''}`}
                      className="flex flex-wrap sm:flex-nowrap items-center gap-1.5 min-w-0 flex-1 text-left rounded-sm min-h-[24px] cursor-pointer hover:text-cyan-300 focus-visible:text-cyan-300 transition"
                    >
                      {(span.rpcNameInferred || span.parentInferred) && (
                        <span
                          className="sm:hidden shrink-0 w-1.5 h-1.5 rounded-full bg-amber-400"
                          title="Inferred by KubeVision (recovered, not observed) — open the span for details."
                        />
                      )}
                      <span
                        className={`text-[10px] px-2 py-0.5 rounded border font-semibold shrink-0 max-w-[75%] truncate sm:max-w-none ${sColor.chip}`}
                        title={span.serviceName}
                      >
                        {span.serviceName}
                      </span>
                      {isError && (
                        <AlertTriangle className="w-3 h-3 shrink-0 text-rose-400" aria-hidden="true" />
                      )}
                      <span
                        className={`w-full sm:w-auto min-w-0 truncate font-medium text-slate-200 group-hover:text-cyan-300 transition ${
                          isError ? 'text-rose-400 font-bold' : ''
                        }`}
                        title={span.operationName}
                      >
                        {span.operationName}
                      </span>
                      {span.parentInferred && (
                        <span
                          className="hidden sm:inline-block shrink-0 text-[9px] px-1.5 py-0.5 rounded border border-amber-500/30 bg-amber-500/10 text-amber-400 font-semibold"
                          title="Parent link inferred by KubeVision: the eBPF collector could not capture the in-process call-site parent (known limitation on long-lived multiplexed HTTP/2/gRPC connections). This span was re-attached to its caller's hosting span by time-window adjacency — an inference, not an observation."
                        >
                          link inferred
                        </span>
                      )}
                      {span.rpcNameInferred && (
                        <span
                          className="hidden sm:inline-block shrink-0 text-[9px] px-1.5 py-0.5 rounded border border-amber-500/30 bg-amber-500/10 text-amber-400 font-semibold"
                          title="Method recovered by KubeVision: the eBPF collector could not decode this connection's HPACK-compressed gRPC path (the connection predates OBI, so the method never crossed the wire while OBI was attached). The method was copied from the opposite end of the same call in this trace — an inference, not an observation."
                        >
                          method inferred
                        </span>
                      )}
                    </button>
                  </div>

                  {/* Right Column: Timeline Duration Bar */}
                  <div
                    onClick={() => setSelectedSpan(span)}
                    aria-hidden="true"
                    className="col-span-7 relative h-7 flex items-center pr-4 cursor-pointer"
                  >
                    {/* Background grid guide line */}
                    <div className="absolute inset-0 flex justify-between pointer-events-none opacity-20">
                      <div className="border-r border-slate-600 h-full w-1/4" />
                      <div className="border-r border-slate-600 h-full w-1/4" />
                      <div className="border-r border-slate-600 h-full w-1/4" />
                      <div className="border-r border-slate-600 h-full w-1/4" />
                    </div>

                    {/* Collapsed >=500ms idle gap markers */}
                    {rawTimeline.collapsedGaps.map((gap, gi) => {
                      const gLeft = clamp01((gap.startFrac - eff.start) / viewDenom) * 100;
                      const gRight = clamp01((gap.endFrac - eff.start) / viewDenom) * 100;
                      const gWidth = gRight - gLeft;
                      if (gWidth <= 0.2) return null;
                      return (
                        <div
                          key={gi}
                          style={{ left: `${gLeft}%`, width: `${gWidth}%` }}
                          className="absolute inset-y-0 border-x border-dashed border-amber-500/40 bg-amber-500/5 pointer-events-none flex items-center justify-center"
                          title={`Collapsed idle gap: ${formatNs(gap.durationNs)}`}
                        >
                          {idx === 0 && (
                            <span className="text-[8px] text-amber-300/80 bg-slate-900/90 px-1 rounded">
                              ⋯{formatNs(gap.durationNs)}
                            </span>
                          )}
                        </div>
                      );
                    })}

                    {/* Gantt Bar */}
                    {inView && (
                      <div
                        style={{
                          left: `${leftPercent}%`,
                          width: `${widthPercent}%`,
                          minWidth: 2,
                        }}
                        className={`absolute h-4 rounded-md shadow-sm transition-[opacity,filter] duration-150 kv-hover-brighten ${
                          isError ? errorFill : sColor.bar
                        } opacity-90`}
                      />
                    )}

                    {/* Historical P95 baseline tick */}
                    {inView && baselineOverlay && baselineMarkerPercent !== null && (
                      <div
                        style={{ left: `${baselineMarkerPercent}%` }}
                        className="absolute top-1 bottom-1 w-0 border-l-2 border-dashed border-cyan-300/90 pointer-events-none"
                        title={
                          baselineOverlay.isMinBucketFloor
                            ? `Baseline P95 ceiling (${baselineOverlay.endpoint}): ≤ ${formatNs(baselineOverlay.thresholdNs)} (5 ms min bucket)`
                            : `Baseline P95 (${baselineOverlay.endpoint}): ${formatNs(baselineOverlay.p95Ns)}`
                        }
                      />
                    )}

                    {/* Duration Label + Baseline Ratio Badge */}
                    {inView && (
                      <span
                        style={
                          labelAfter
                            ? { left: `calc(${leftPercent}% + ${widthPercent}% + 8px)` }
                            : labelInside
                              ? { right: `${100 - endPercent}%`, paddingRight: 8 }
                              : { right: `${100 - leftPercent}%`, paddingRight: 8 }
                        }
                        title={baselineDurationTitle}
                        className={`absolute flex items-center gap-1.5 text-[10px] font-mono whitespace-nowrap ${
                          labelInside ? insideBarTextClass : 'text-slate-400'
                        }`}
                      >
                        <span>{formatNs(span.duration)}</span>
                        {showInlineBaseline && baselineOverlay && (
                          <span
                            className={`text-[9px] tabular-nums ${
                              labelInside ? insideBarSecondaryClass : 'text-cyan-300/75'
                            }`}
                          >
                            {baselineOverlay.isMinBucketFloor
                              ? '· p95 ≤5 ms'
                              : `· p95 ${formatNs(baselineOverlay.p95Ns)}${baselineOverlay.inTraceWindow ? '' : ' →'}`}
                          </span>
                        )}
                        {baselineOverlay && p95Ratio !== undefined && p95Ratio >= 1.5 && (
                          <span
                            className={`px-1 rounded-sm text-[9px] font-semibold ${
                              p95Ratio >= 3
                                ? 'bg-rose-500/20 text-rose-300 border border-rose-500/40'
                                : 'bg-amber-500/20 text-amber-300 border border-amber-500/40'
                            }`}
                            title={
                              baselineOverlay.isMinBucketFloor
                                ? `Span duration (${formatNs(span.duration)}) vs ≤ ${formatNs(baselineOverlay.thresholdNs)} min-bucket P95 ceiling for ${baselineOverlay.endpoint}`
                                : `Span duration (${formatNs(span.duration)}) vs baseline P95 (${formatNs(baselineOverlay.p95Ns)}) for ${baselineOverlay.endpoint}`
                            }
                          >
                            {baselineOverlay.isMinBucketFloor
                              ? `≥${p95Ratio.toFixed(1)}× <5ms`
                              : `${p95Ratio.toFixed(1)}× p95`}
                          </span>
                        )}
                      </span>
                    )}
                  </div>
                </div>
              );
            })
          ) : (
            <div className="p-8 text-center text-slate-400 italic">No spans recorded for this trace.</div>
          )}
        </div>
      </div>
      )}

      {/* Span Details — right-docked panel so the waterfall stays visible */}
      {selectedSpan && (
        <SpanDetail
          span={selectedSpan}
          baseline={findSpanBaseline(selectedSpan, baselinesByService[selectedSpan.serviceName])}
          onClose={() => setSelectedSpan(null)}
          cascadeRole={cascade.roles.get(selectedSpan.spanId)}
          origin={cascade.origin}
          culprit={cascade.culprit}
          onSelectSpan={(span) => setSelectedSpan(span)}
        />
      )}

      {showRelatedLogs && (
        <TraceLogsPanel traceId={trace.traceId} onClose={() => setShowRelatedLogs(false)} />
      )}
    </div>
  );
};
