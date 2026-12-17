import React, { useMemo, useState } from 'react';
import { GitCommit, Info } from 'lucide-react';
import { api } from '../../services/api';
import { usePolledResource } from '../../hooks/usePolledResource';
import { formatErrorRate, formatMs, formatRate } from '../../lib/format';
import { toEpochSecondsRange } from '../../lib/urlState';
import type { CustomTimeRange } from '../../context/useApp';
import type {
  DeploymentRollout,
  LatencyHeatmapSeries,
  ServiceMetricsPoint,
  ServiceTimeSeries,
} from '../../types/api';
import { LoadingSpinner } from '../common/LoadingSpinner';

interface SharedMetricsProps {
  serviceName: string;
  namespace?: string;
  timeWindow: string;
  customRange: CustomTimeRange | null;
  refreshCount: number;
}

interface ParsedRollout extends DeploymentRollout {
  epochSec: number;
}

const CHART_WIDTH = 560;
const CHART_HEIGHT = 132;
const PAD_LEFT = 42;
const PAD_RIGHT = 12;
const PAD_TOP = 14;
const PAD_BOTTOM = 22;

function formatShortClock(epochSec: number): string {
  return new Date(epochSec * 1000).toLocaleTimeString([], {
    hour: '2-digit',
    minute: '2-digit',
  });
}

function buildPolylinePath(points: { x: number; y: number }[]): string {
  if (points.length === 0) return '';
  return points
    .map((pt, idx) => `${idx === 0 ? 'M' : 'L'}${pt.x.toFixed(1)},${pt.y.toFixed(1)}`)
    .join(' ');
}

function projectSeries(
  points: ServiceMetricsPoint[],
  startSec: number,
  endSec: number,
  valueOf: (pt: ServiceMetricsPoint) => number,
  maxValue: number,
): { x: number; y: number }[] {
  const plotW = CHART_WIDTH - PAD_LEFT - PAD_RIGHT;
  const plotH = CHART_HEIGHT - PAD_TOP - PAD_BOTTOM;
  const span = Math.max(1, endSec - startSec);
  const safeMax = maxValue > 0 ? maxValue : 1;

  return points.map((pt) => {
    const ratioX = Math.min(1, Math.max(0, (pt.timestamp - startSec) / span));
    const ratioY = Math.min(1, Math.max(0, valueOf(pt) / safeMax));
    return {
      x: PAD_LEFT + ratioX * plotW,
      y: PAD_TOP + (1 - ratioY) * plotH,
    };
  });
}

function projectX(tsSec: number, startSec: number, endSec: number): number {
  const plotW = CHART_WIDTH - PAD_LEFT - PAD_RIGHT;
  const span = Math.max(1, endSec - startSec);
  const ratio = Math.min(1, Math.max(0, (tsSec - startSec) / span));
  return PAD_LEFT + ratio * plotW;
}

function parseRolloutMarkers(markers: DeploymentRollout[] | undefined, startSec: number, endSec: number): ParsedRollout[] {
  if (!markers || markers.length === 0) return [];
  return markers
    .map((m) => ({
      ...m,
      epochSec: Math.floor(Date.parse(m.timestamp) / 1000),
    }))
    .filter((m) => Number.isFinite(m.epochSec) && m.epochSec >= startSec && m.epochSec <= endSec);
}

function RolloutPopover({ rollout }: { rollout: ParsedRollout }) {
  const images = rollout.newImages ?? [];
  return (
    <div className="rounded-md border border-violet-500/40 bg-slate-900/95 px-3 py-2 text-[11px] font-mono text-slate-200 shadow-lg space-y-1">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="inline-flex items-center gap-1 font-semibold text-violet-300">
          <GitCommit className="w-3.5 h-3.5" aria-hidden="true" />
          <span>
            {rollout.deployment} rev {rollout.revision || '?'}
          </span>
        </span>
        <span className="text-slate-400">
          {new Date(rollout.epochSec * 1000).toLocaleString()}
        </span>
      </div>
      {rollout.summary && (
        <div className="text-[10px] text-slate-300 break-all">{rollout.summary}</div>
      )}
      {images.length > 0 && (
        <div className="text-[10px] text-cyan-300 break-all">
          {images.join(', ')}
        </div>
      )}
    </div>
  );
}

function HeatmapGrid({
  heatmap,
  startSec,
  endSec,
}: {
  heatmap: LatencyHeatmapSeries;
  startSec: number;
  endSec: number;
}) {
  const maxVal = useMemo(() => {
    let maxCount = 0;
    for (const row of heatmap.counts) {
      for (const val of row) {
        if (val > maxCount) maxCount = val;
      }
    }
    return maxCount;
  }, [heatmap]);

  const bucketCount = heatmap.buckets.length;
  const tsCount = heatmap.timestamps.length;
  if (bucketCount === 0 || tsCount === 0 || maxVal <= 0) return null;

  const plotW = CHART_WIDTH - PAD_LEFT - PAD_RIGHT;
  const plotH = CHART_HEIGHT - PAD_TOP - PAD_BOTTOM;
  const rowH = plotH / bucketCount;
  const colW = Math.max(4, plotW / tsCount);

  return (
    <g aria-label="Latency bucket distribution heatmap">
      {heatmap.buckets.map((bucketLabel, bIdx) => {
        const row = heatmap.counts[bIdx] ?? [];
        // Slowest buckets sit near top of Y axis
        const displayRow = bucketCount - 1 - bIdx;
        const y = PAD_TOP + displayRow * rowH;
        return heatmap.timestamps.map((ts, tIdx) => {
          const val = row[tIdx] ?? 0;
          const intensity = Math.min(1, Math.max(0, val / maxVal));
          if (intensity <= 0.02) return null;
          const x = projectX(ts, startSec, endSec) - colW / 2;
          return (
            <rect
              key={`${bucketLabel}-${tIdx}`}
              x={Math.max(PAD_LEFT, x)}
              y={y}
              width={Math.min(colW, CHART_WIDTH - PAD_RIGHT - Math.max(PAD_LEFT, x))}
              height={Math.max(2, rowH - 1)}
              fill={`rgba(34, 211, 238, ${(intensity * 0.35).toFixed(2)})`}
              rx={1}
            />
          );
        });
      })}
    </g>
  );
}

export const ServiceRedCharts: React.FC<SharedMetricsProps> = ({
  serviceName,
  namespace,
  timeWindow,
  customRange,
  refreshCount,
}) => {
  const [hoveredIdx, setHoveredIdx] = useState<number | null>(null);
  const [selectedRollout, setSelectedRollout] = useState<ParsedRollout | null>(null);

  const rangeBounds = toEpochSecondsRange(customRange);
  const { data, loading, error } = usePolledResource<ServiceTimeSeries | null>(
    (signal) =>
      api.getServiceMetrics(
        serviceName,
        {
          namespace,
          window: customRange ? undefined : timeWindow,
          start: rangeBounds.start,
          end: rangeBounds.end,
        },
        signal,
      ),
    {
      initialData: null,
      refreshCount,
      deps: [serviceName, namespace, timeWindow, customRange],
    },
  );

  if (loading && !data) {
    return (
      <div className="py-4">
        <LoadingSpinner size="sm" message="Loading RED time-series…" />
      </div>
    );
  }

  if (error && !data) {
    return (
      <div className="rounded border border-rose-500/30 bg-rose-500/10 px-3 py-2 text-[11px] font-mono text-rose-200">
        Time-series unavailable: {error}
      </div>
    );
  }

  if (!data || data.metricsError || data.points.length === 0) {
    return (
      <div className="rounded border border-slate-800 bg-slate-900/50 px-3 py-2.5 text-[11px] font-mono text-slate-400">
        {data?.metricsError
          ? `Time-series unavailable: ${data.metricsError}`
          : `No time-series metrics recorded for ${serviceName} in this window.`}
      </div>
    );
  }

  const { points, startSec, endSec } = data;
  const rollouts = parseRolloutMarkers(data.markers, startSec, endSec);
  const maxRps = Math.max(0.1, ...points.map((p) => p.rate));
  const maxLatencyMs = Math.max(
    1,
    ...points.map((p) => Math.max(p.latencyP99, p.latencyP95, p.latencyP50) * 1000),
  );

  const rpsCoords = projectSeries(points, startSec, endSec, (p) => p.rate, maxRps);
  const errCoords = projectSeries(points, startSec, endSec, (p) => p.rate * p.errorRate, maxRps);
  const p50Coords = projectSeries(points, startSec, endSec, (p) => p.latencyP50 * 1000, maxLatencyMs);
  const p95Coords = projectSeries(points, startSec, endSec, (p) => p.latencyP95 * 1000, maxLatencyMs);
  const p99Coords = projectSeries(points, startSec, endSec, (p) => p.latencyP99 * 1000, maxLatencyMs);

  const baselineY = CHART_HEIGHT - PAD_BOTTOM;
  const areaPath =
    rpsCoords.length > 0
      ? `${buildPolylinePath(rpsCoords)} L${rpsCoords[rpsCoords.length - 1].x.toFixed(1)},${baselineY} L${rpsCoords[0].x.toFixed(1)},${baselineY} Z`
      : '';

  const hoveredPoint = hoveredIdx !== null ? points[hoveredIdx] ?? null : null;
  const hoveredX = hoveredPoint ? projectX(hoveredPoint.timestamp, startSec, endSec) : null;

  const handleSvgMouseMove = (e: React.MouseEvent<SVGSVGElement>) => {
    if (points.length === 0) return;
    const rect = e.currentTarget.getBoundingClientRect();
    const relX = ((e.clientX - rect.left) / Math.max(1, rect.width)) * CHART_WIDTH;
    const ratio = Math.min(
      1,
      Math.max(0, (relX - PAD_LEFT) / Math.max(1, CHART_WIDTH - PAD_LEFT - PAD_RIGHT)),
    );
    const targetTs = startSec + ratio * (endSec - startSec);
    let nearest = 0;
    let bestDist = Infinity;
    points.forEach((pt, idx) => {
      const dist = Math.abs(pt.timestamp - targetTs);
      if (dist < bestDist) {
        bestDist = dist;
        nearest = idx;
      }
    });
    setHoveredIdx(nearest);
  };

  return (
    <div className="space-y-3 rounded-md border border-slate-800 bg-slate-900/50 p-3">
      <div className="flex flex-wrap items-center justify-between gap-2 text-[11px] font-mono">
        <div className="flex flex-wrap items-center gap-3 text-slate-300">
          <span className="font-semibold uppercase tracking-wider text-slate-400">
            RED Time Series ({points.length} pts · {data.stepSec}s step)
          </span>
          {hoveredPoint && (
            <span className="text-cyan-300 tabular-nums">
              {formatShortClock(hoveredPoint.timestamp)} · {formatRate(hoveredPoint.rate)} ·{' '}
              {formatErrorRate(hoveredPoint.errorRate)} · p95 {formatMs(hoveredPoint.latencyP95 * 1000)}
            </span>
          )}
        </div>
        {rollouts.length > 0 && (
          <div className="flex flex-wrap items-center gap-1.5">
            {rollouts.map((r) => (
              <button
                key={`${r.deployment}-${r.revision}-${r.timestamp}`}
                type="button"
                onClick={() =>
                  setSelectedRollout((prev) =>
                    prev?.revision === r.revision && prev?.timestamp === r.timestamp ? null : r,
                  )
                }
                className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 text-[10px] cursor-pointer ${
                  selectedRollout?.revision === r.revision && selectedRollout?.timestamp === r.timestamp
                    ? 'border-violet-400 bg-violet-500/20 text-violet-200'
                    : 'border-violet-500/30 bg-violet-500/10 text-violet-300 hover:border-violet-400'
                }`}
              >
                <GitCommit className="w-3 h-3" aria-hidden="true" />
                <span>rev {r.revision || '?'}</span>
              </button>
            ))}
          </div>
        )}
      </div>

      {!data.markersAvailable && (
        <div className="flex items-center gap-1.5 text-[10px] font-mono text-slate-400">
          <Info className="w-3 h-3 text-slate-500 shrink-0" aria-hidden="true" />
          <span>Deployment rollout markers unavailable (Apps API access restricted or none found).</span>
        </div>
      )}

      {selectedRollout && <RolloutPopover rollout={selectedRollout} />}

      <div className="grid grid-cols-1 lg:grid-cols-2 gap-3">
        {/* Chart 1: Request Rate & Errors */}
        <div className="rounded border border-slate-800/80 bg-slate-950/70 p-2.5">
          <div className="flex items-center justify-between text-[10px] font-mono text-slate-400 mb-1">
            <span className="font-semibold text-slate-300">Request Rate &amp; Errors</span>
            <div className="flex items-center gap-3">
              <span className="inline-flex items-center gap-1 text-cyan-300">
                <span className="w-2 h-0.5 bg-cyan-400 inline-block" /> RPS
              </span>
              <span className="inline-flex items-center gap-1 text-rose-300">
                <span className="w-2 h-0.5 bg-rose-500 inline-block" /> Errors/s
              </span>
            </div>
          </div>
          <svg
            viewBox={`0 0 ${CHART_WIDTH} ${CHART_HEIGHT}`}
            className="w-full h-32 select-none"
            onMouseMove={handleSvgMouseMove}
            onMouseLeave={() => setHoveredIdx(null)}
            role="img"
            aria-label={`Request rate and error rate chart for ${serviceName}`}
          >
            <line
              x1={PAD_LEFT}
              y1={baselineY}
              x2={CHART_WIDTH - PAD_RIGHT}
              y2={baselineY}
              stroke="#1e293b"
              strokeWidth="1"
            />
            <text x={PAD_LEFT - 6} y={PAD_TOP + 6} textAnchor="end" fill="#64748b" fontSize="9">
              {maxRps.toFixed(1)}
            </text>
            <text x={PAD_LEFT - 6} y={baselineY} textAnchor="end" fill="#64748b" fontSize="9">
              0
            </text>
            <text x={PAD_LEFT} y={CHART_HEIGHT - 4} textAnchor="start" fill="#64748b" fontSize="9">
              {formatShortClock(startSec)}
            </text>
            <text x={CHART_WIDTH - PAD_RIGHT} y={CHART_HEIGHT - 4} textAnchor="end" fill="#64748b" fontSize="9">
              {formatShortClock(endSec)}
            </text>

            {areaPath && <path d={areaPath} fill="rgba(34, 211, 238, 0.12)" />}
            <path d={buildPolylinePath(rpsCoords)} fill="none" stroke="#22d3ee" strokeWidth="1.8" />
            <path d={buildPolylinePath(errCoords)} fill="none" stroke="#f43f5e" strokeWidth="1.6" />

            {rollouts.map((r) => {
              const rx = projectX(r.epochSec, startSec, endSec);
              return (
                <line
                  key={`r1-${r.revision}-${r.timestamp}`}
                  x1={rx}
                  y1={PAD_TOP}
                  x2={rx}
                  y2={baselineY}
                  stroke="#a78bfa"
                  strokeWidth="1.2"
                  strokeDasharray="3 3"
                />
              );
            })}

            {hoveredX !== null && (
              <line
                x1={hoveredX}
                y1={PAD_TOP}
                x2={hoveredX}
                y2={baselineY}
                stroke="#94a3b8"
                strokeWidth="1"
                strokeDasharray="2 2"
              />
            )}
          </svg>
        </div>

        {/* Chart 2: Latency Quantiles & Heatmap */}
        <div className="rounded border border-slate-800/80 bg-slate-950/70 p-2.5">
          <div className="flex items-center justify-between text-[10px] font-mono text-slate-400 mb-1">
            <span className="font-semibold text-slate-300">Latency Quantiles &amp; Distribution</span>
            <div className="flex items-center gap-2.5">
              <span className="text-slate-400">p50</span>
              <span className="text-amber-300">p95</span>
              <span className="text-rose-300">p99</span>
            </div>
          </div>
          <svg
            viewBox={`0 0 ${CHART_WIDTH} ${CHART_HEIGHT}`}
            className="w-full h-32 select-none"
            onMouseMove={handleSvgMouseMove}
            onMouseLeave={() => setHoveredIdx(null)}
            role="img"
            aria-label={`Latency quantiles and heatmap chart for ${serviceName}`}
          >
            <line
              x1={PAD_LEFT}
              y1={baselineY}
              x2={CHART_WIDTH - PAD_RIGHT}
              y2={baselineY}
              stroke="#1e293b"
              strokeWidth="1"
            />
            <text x={PAD_LEFT - 6} y={PAD_TOP + 6} textAnchor="end" fill="#64748b" fontSize="9">
              {Math.round(maxLatencyMs)}ms
            </text>
            <text x={PAD_LEFT - 6} y={baselineY} textAnchor="end" fill="#64748b" fontSize="9">
              0
            </text>
            <text x={PAD_LEFT} y={CHART_HEIGHT - 4} textAnchor="start" fill="#64748b" fontSize="9">
              {formatShortClock(startSec)}
            </text>
            <text x={CHART_WIDTH - PAD_RIGHT} y={CHART_HEIGHT - 4} textAnchor="end" fill="#64748b" fontSize="9">
              {formatShortClock(endSec)}
            </text>

            {data.heatmap && (
              <HeatmapGrid heatmap={data.heatmap} startSec={startSec} endSec={endSec} />
            )}

            <path d={buildPolylinePath(p50Coords)} fill="none" stroke="#94a3b8" strokeWidth="1.2" />
            <path d={buildPolylinePath(p95Coords)} fill="none" stroke="#fbbf24" strokeWidth="1.8" />
            <path d={buildPolylinePath(p99Coords)} fill="none" stroke="#fb7185" strokeWidth="1.3" strokeDasharray="3 2" />

            {rollouts.map((r) => {
              const rx = projectX(r.epochSec, startSec, endSec);
              return (
                <line
                  key={`r2-${r.revision}-${r.timestamp}`}
                  x1={rx}
                  y1={PAD_TOP}
                  x2={rx}
                  y2={baselineY}
                  stroke="#a78bfa"
                  strokeWidth="1.2"
                  strokeDasharray="3 3"
                />
              );
            })}

            {hoveredX !== null && (
              <line
                x1={hoveredX}
                y1={PAD_TOP}
                x2={hoveredX}
                y2={baselineY}
                stroke="#94a3b8"
                strokeWidth="1"
                strokeDasharray="2 2"
              />
            )}
          </svg>
        </div>
      </div>
    </div>
  );
};

export const NodeRedSparklines: React.FC<
  SharedMetricsProps & { fallbackErrorRate?: number }
> = ({
  serviceName,
  namespace,
  timeWindow,
  customRange,
  refreshCount,
  fallbackErrorRate,
}) => {
  const rangeBounds = toEpochSecondsRange(customRange);
  const { data, loading } = usePolledResource<ServiceTimeSeries | null>(
    (signal) =>
      api.getServiceMetrics(
        serviceName,
        {
          namespace,
          window: customRange ? undefined : timeWindow,
          start: rangeBounds.start,
          end: rangeBounds.end,
        },
        signal,
      ),
    {
      initialData: null,
      refreshCount,
      deps: [serviceName, namespace, timeWindow, customRange],
    },
  );

  if (loading && !data) {
    return (
      <div className="rounded border border-slate-800 bg-slate-950/60 px-3 py-2 text-[10px] font-mono text-slate-400">
        Loading RED trends…
      </div>
    );
  }

  if (!data || data.metricsError || data.points.length < 2) {
    return null;
  }

  const { points, startSec, endSec } = data;
  const rollouts = parseRolloutMarkers(data.markers, startSec, endSec);
  const w = 104;
  const h = 28;
  const span = Math.max(1, endSec - startSec);

  const renderSpark = (
    label: string,
    latestText: string,
    stroke: string,
    accessor: (p: ServiceMetricsPoint) => number,
  ) => {
    const maxVal = Math.max(0.0001, ...points.map(accessor));
    const path = points
      .map((pt, idx) => {
        const x = ((pt.timestamp - startSec) / span) * w;
        const y = h - 3 - Math.min(1, Math.max(0, accessor(pt) / maxVal)) * (h - 6);
        return `${idx === 0 ? 'M' : 'L'}${x.toFixed(1)},${y.toFixed(1)}`;
      })
      .join(' ');
    return (
      <div className="rounded border border-slate-800 bg-slate-950/70 p-2 font-mono">
        <div className="flex items-center justify-between text-[9px] text-slate-400 mb-1">
          <span>{label}</span>
          <span className="text-slate-200 tabular-nums">{latestText}</span>
        </div>
        <svg viewBox={`0 0 ${w} ${h}`} className="w-full h-7">
          {rollouts.map((r) => {
            const rx = ((r.epochSec - startSec) / span) * w;
            return (
              <line
                key={`${label}-${r.revision}-${r.timestamp}`}
                x1={rx}
                y1={0}
                x2={rx}
                y2={h}
                stroke="#a78bfa"
                strokeWidth="1"
                strokeDasharray="2 2"
              />
            );
          })}
          <path d={path} fill="none" stroke={stroke} strokeWidth="1.5" />
        </svg>
      </div>
    );
  };

  const latest = points[points.length - 1];
  const peakErr = Math.max(0, ...points.map((p) => p.errorRate));
  const errDisplayText =
    latest.errorRate > 0
      ? formatErrorRate(latest.errorRate)
      : peakErr > 0
        ? `peak ${formatErrorRate(peakErr)}`
        : fallbackErrorRate && fallbackErrorRate > 0
          ? formatErrorRate(fallbackErrorRate)
          : formatErrorRate(0);

  return (
    <div className="space-y-1.5">
      <div className="flex items-center justify-between text-[10px] font-mono text-slate-400">
        <span className="uppercase tracking-wider">RED Trends</span>
        {rollouts.length > 0 && (
          <span className="text-violet-300">{rollouts.length} rollout{rollouts.length === 1 ? '' : 's'}</span>
        )}
      </div>
      <div className="grid grid-cols-3 gap-2">
        {renderSpark('RPS', formatRate(latest.rate), '#22d3ee', (p) => p.rate)}
        {renderSpark('Err%', errDisplayText, '#f43f5e', (p) => p.errorRate * 100)}
        {renderSpark('P95', formatMs(latest.latencyP95 * 1000), '#fbbf24', (p) => p.latencyP95 * 1000)}
      </div>
    </div>
  );
};
