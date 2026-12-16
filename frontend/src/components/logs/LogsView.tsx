import React, { useState, useEffect, useMemo, useRef } from 'react';
import { useApp } from '../../context/useApp';
import { api, isAbortError } from '../../services/api';
import { LogEntry, LogVolumeBucket } from '../../types/api';
import { LogEntryRow } from './LogEntryRow';
import { FilterCombobox, ComboboxOption } from './FilterCombobox';
import { LoadingSpinner } from '../common/LoadingSpinner';
import { EmptyState } from '../common/EmptyState';
import { ToggleButton, ToggleGroup } from '../common/ToggleButton';
import { IconButton } from '../common/IconButton';
import { StatusBanner } from '../common/StatusBanner';
import { formatErrorRate } from '../../lib/format';
import { windowDurationMs, toUnixNanos } from '../../lib/logs';
import {
  Search,
  Server,
  RefreshCw,
  Code2,
  Trash2,
} from 'lucide-react';

const RECENT_KEYWORDS_KEY = 'kubevision.logs.recentKeywords';
const MAX_RECENT_KEYWORDS = 5;
const DNS_SUBDOMAIN_RE = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/;

const KEYWORD_PRESETS: ComboboxOption[] = [
  { group: 'Presets', value: 'error|fatal|panic|exception', label: 'Errors & panics' },
  { group: 'Presets', value: 'warn|warning', label: 'Warnings' },
  { group: 'Presets', value: 'timeout|deadline', label: 'Timeouts' },
  { group: 'Presets', value: 'refused|unavailable|reset', label: 'Connection failures' },
];

const readRecentKeywords = (): string[] => {
  try {
    const raw = sessionStorage.getItem(RECENT_KEYWORDS_KEY);
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    return Array.isArray(parsed) ? parsed.filter((x): x is string => typeof x === 'string' && x.trim() !== '') : [];
  } catch {
    return [];
  }
};

const podOf = (entry: LogEntry): string =>
  entry.labels?.kubernetes_pod_name || entry.labels?.pod || entry.stream || 'unknown';

export const LogsView: React.FC = () => {
  const {
    activeNamespace,
    refreshCount,
    timeWindow,
    config,
    selectedService,
    logSeed,
    setLogSeed,
    navResetCount,
  } = useApp();
  const showK8sMetadata = config?.display.showK8sMetadata ?? true;

  const [logs, setLogs] = useState<LogEntry[]>([]);
  const [logVolume, setLogVolume] = useState<(LogVolumeBucket[] & { stepSec?: number })>([]);
  const [volumeError, setVolumeError] = useState<string | null>(null);
  const [loading, setLoading] = useState<boolean>(true);
  const [error, setError] = useState<string | null>(null);

  const [podQuery, setPodQuery] = useState<string>(selectedService || '');
  const [filterText, setFilterText] = useState<string>('');
  const [limit, setLimit] = useState<number>(100);
  const [rawMode, setRawMode] = useState<boolean>(false);
  const [viewMode, setViewMode] = useState<'interleaved' | 'byPod'>('interleaved');
  const [bucketErrorFilterActive, setBucketErrorFilterActive] = useState<boolean>(false);

  // A keyword seeded by a cross-view pivot ("view error logs") can legitimately
  // match nothing: most services never log transport-level failures. Track that
  // provenance so an empty result falls back to the unfiltered stream instead of
  // reporting "no logs" while the service is clearly emitting.
  const [seedFilter, setSeedFilter] = useState<string | null>(null);
  // Time range seeded by a trace/event pivot or volume bucket click; null means "use the live header window".
  const [seededRange, setSeededRange] = useState<{
    fromNs: number;
    toNs: number;
    label?: string;
    bucketTs?: number;
    bucketErrors?: number;
  } | null>(null);
  const [filterFallback, setFilterFallback] = useState<{ keyword: string; count: number } | null>(null);

  // One-shot seed: a cross-view navigation (e.g. topology "Error logs") may
  // preset the keyword filter. Apply once, then clear so a later manual edit
  // is not overwritten.
  useEffect(() => {
    if (logSeed?.keyword !== undefined) {
      setFilterText(logSeed.keyword);
      setSeedFilter(logSeed.keyword || null);
      setFilterFallback(null);
    }
    if (logSeed?.pod !== undefined) {
      setPodQuery(logSeed.pod);
    }
    if (logSeed?.fromNs !== undefined && logSeed?.toNs !== undefined) {
      setSeededRange({
        fromNs: logSeed.fromNs,
        toNs: logSeed.toNs,
        label: logSeed.label || 'around trace',
      });
    }
    if (logSeed) {
      setLogSeed(null);
    }
  }, [logSeed, setLogSeed]);

  // Debounced copies: typing in either input must not fire one backend query
  // per keystroke.
  const [debouncedPod, setDebouncedPod] = useState(podQuery);
  const [debouncedFilter, setDebouncedFilter] = useState(filterText);

  const logContainerRef = useRef<HTMLDivElement>(null);
  const requestSeq = useRef(0);
  const fetchAbortRef = useRef<AbortController | null>(null);
  const isFirstRender = useRef(true);
  const initialNavResetRef = useRef(navResetCount);

  const resetBucketSelection = () => {
    setSeededRange(null);
    if (bucketErrorFilterActive) {
      setFilterText('');
      setBucketErrorFilterActive(false);
    }
  };

  useEffect(() => {
    if (navResetCount === initialNavResetRef.current) return;
    initialNavResetRef.current = navResetCount;
    setPodQuery('');
    setDebouncedPod('');
    setFilterText('');
    setDebouncedFilter('');
    setSeedFilter(null);
    setFilterFallback(null);
    setSeededRange(null);
    setBucketErrorFilterActive(false);
  }, [navResetCount]);

  useEffect(() => {
    const t = setTimeout(() => setDebouncedPod(podQuery), 300);
    return () => clearTimeout(t);
  }, [podQuery]);

  useEffect(() => {
    const t = setTimeout(() => setDebouncedFilter(filterText), 300);
    return () => clearTimeout(t);
  }, [filterText]);

  const fetchLogs = async (background = false) => {
    fetchAbortRef.current?.abort();
    const controller = new AbortController();
    fetchAbortRef.current = controller;

    if (!background) setLoading(true);
    setError(null);
    const seq = ++requestSeq.current;
    // Bounds are computed per request so a refetch covers the window ending now.
    const endMs = Date.now();
    const start = seededRange
      ? String(Math.floor(seededRange.fromNs))
      : toUnixNanos(endMs - windowDurationMs(timeWindow));
    const end = seededRange ? String(Math.floor(seededRange.toNs)) : toUnixNanos(endMs);
    try {
      // Keep the full timeWindow histogram intact when zooming into a clicked
      // bucket so the user can see which bar is active, keep seeing error spikes,
      // and click another bar or jump back at any time.
      if (!seededRange?.bucketTs) {
        setVolumeError(null);
        api.getLogVolume(
          {
            namespace: activeNamespace,
            service: debouncedPod || undefined,
            ...(seededRange
              ? {
                  start: Math.floor(seededRange.fromNs / 1e9),
                  end: Math.ceil(seededRange.toNs / 1e9),
                }
              : { window: timeWindow }),
          },
          controller.signal
        ).then((vol) => {
          if (seq === requestSeq.current && !controller.signal.aborted) setLogVolume(vol);
        }).catch((err: unknown) => {
          if (seq === requestSeq.current && !controller.signal.aborted && !isAbortError(err)) {
            setVolumeError(err instanceof Error ? err.message : 'Failed to load log volume');
          }
        });
      }

      const data = await api.getLogs(
        {
          namespace: activeNamespace,
          pod: debouncedPod || undefined,
          filter: debouncedFilter || undefined,
          limit,
          start,
          end,
        },
        controller.signal
      );
      if (seq !== requestSeq.current || controller.signal.aborted) return;
      if (data.length === 0 && debouncedFilter && seedFilter && debouncedFilter === seedFilter) {
        const unfiltered = await api.getLogs(
          {
            namespace: activeNamespace,
            pod: debouncedPod || undefined,
            limit,
            start,
            end,
          },
          controller.signal
        );
        if (seq !== requestSeq.current || controller.signal.aborted) return;
        if (unfiltered.length > 0) {
          setLogs(unfiltered);
          setFilterFallback({ keyword: debouncedFilter, count: unfiltered.length });
          setSeedFilter(null);
          return;
        }
      }
      setFilterFallback(null);
      setLogs(data);
    } catch (err: any) {
      if (seq !== requestSeq.current || controller.signal.aborted || isAbortError(err)) return;
      setError(err.message);
    } finally {
      if (seq === requestSeq.current && !controller.signal.aborted) setLoading(false);
    }
  };

  useEffect(() => {
    if (!selectedService || logSeed?.pod) return;
    setPodQuery((prev) => (prev === selectedService ? prev : selectedService));
  }, [selectedService, logSeed]);

  useEffect(() => {
    setSeededRange((prev) => (prev?.bucketTs ? null : prev));
  }, [timeWindow, activeNamespace]);

  // Query changes reload visibly; the auto-refresh tick refetches in the
  // background so the open view never blanks out or loses scroll position.
  useEffect(() => {
    fetchLogs();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeNamespace, debouncedPod, debouncedFilter, limit, timeWindow, seededRange]);

  useEffect(() => {
    if (isFirstRender.current) {
      isFirstRender.current = false;
      return;
    }
    fetchLogs(true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [refreshCount]);

  const [podCatalog, setPodCatalog] = useState<{ services: string[]; pods: string[] }>({
    services: [],
    pods: [],
  });
  const [recentKeywords, setRecentKeywords] = useState<string[]>(readRecentKeywords);

  const resetFilterState = () => {
    setSeedFilter(null);
    setFilterFallback(null);
    setBucketErrorFilterActive(false);
  };

  const applyKeywordNow = (value: string) => {
    setFilterText(value);
    setDebouncedFilter(value);
    resetFilterState();
  };

  const applyPodNow = (value: string) => {
    setPodQuery(value);
    setDebouncedPod(value);
  };

  // Fetch namespace services and pods independently from the current log query so
  // selecting one pod never hides the remaining pods/services from the dropdown.
  useEffect(() => {
    let cancelled = false;
    Promise.allSettled([
      api.getServices(activeNamespace, timeWindow),
      api.getClusterInfo(activeNamespace),
    ]).then(([servicesRes, clusterRes]) => {
      if (cancelled) return;
      const services =
        servicesRes.status === 'fulfilled'
          ? Array.from(
              new Set(
                servicesRes.value
                  .map((s) => s.name)
                  .filter((n) => DNS_SUBDOMAIN_RE.test(n))
              )
            ).sort()
          : [];
      const pods =
        clusterRes.status === 'fulfilled'
          ? Array.from(
              new Set(
                (clusterRes.value.pods ?? [])
                  .map((p) => p.name)
                  .filter((n) => DNS_SUBDOMAIN_RE.test(n))
              )
            ).sort()
          : [];
      setPodCatalog({ services, pods });
    });
    return () => {
      cancelled = true;
    };
  }, [activeNamespace, timeWindow]);

  useEffect(() => {
    const trimmed = debouncedFilter.trim();
    if (!trimmed || KEYWORD_PRESETS.some((p) => p.value === trimmed)) return;
    setRecentKeywords((prev) => {
      const next = [trimmed, ...prev.filter((k) => k !== trimmed)].slice(0, MAX_RECENT_KEYWORDS);
      try {
        sessionStorage.setItem(RECENT_KEYWORDS_KEY, JSON.stringify(next));
      } catch {
        // ignore storage quota errors
      }
      return next;
    });
  }, [debouncedFilter]);

  // Pods seen in current log lines supplement live cluster pods (e.g. recently
  // replaced pods still present in Loki history).
  const podServiceOptions = useMemo<ComboboxOption[]>(() => {
    const allPods = new Set<string>(podCatalog.pods);
    for (const e of logs) {
      const p = podOf(e);
      if (p && p !== 'unknown' && DNS_SUBDOMAIN_RE.test(p)) allPods.add(p);
    }
    const serviceItems: ComboboxOption[] = podCatalog.services.map((s) => ({
      group: 'Services',
      value: s,
      label: s,
      hint: 'service',
    }));
    const podItems: ComboboxOption[] = Array.from(allPods)
      .sort()
      .map((p) => ({
        group: 'Pods',
        value: p,
        label: p,
      }));
    return [...serviceItems, ...podItems];
  }, [podCatalog, logs]);

  const keywordOptions = useMemo<ComboboxOption[]>(() => {
    const recentItems: ComboboxOption[] = recentKeywords
      .filter((k) => !KEYWORD_PRESETS.some((p) => p.value === k))
      .map((k) => ({
        group: 'Recent',
        value: k,
        label: k,
      }));
    return [...KEYWORD_PRESETS, ...recentItems];
  }, [recentKeywords]);

  const totalVolumeLogs = useMemo(() => logVolume.reduce((acc, b) => acc + b.total, 0), [logVolume]);
  const totalVolumeErrors = useMemo(() => logVolume.reduce((acc, b) => acc + b.errors, 0), [logVolume]);
  const maxBucketTotal = useMemo(() => Math.max(1, ...logVolume.map((b) => b.total)), [logVolume]);
  const bucketStepSec = useMemo(() => {
    if (typeof logVolume.stepSec === 'number' && logVolume.stepSec > 0) {
      return logVolume.stepSec;
    }
    let minDiff = Number.POSITIVE_INFINITY;
    for (let i = 1; i < logVolume.length; i++) {
      const diff = logVolume[i].timestamp - logVolume[i - 1].timestamp;
      if (diff > 0 && diff < minDiff) minDiff = diff;
    }
    return Number.isFinite(minDiff) ? minDiff : 60;
  }, [logVolume]);

  // "By pod" grouping: one section per pod, most recently active pod first.
  const groupedByPod = useMemo(() => {
    if (viewMode !== 'byPod') return null;
    const byPod = new Map<string, LogEntry[]>();
    for (const e of logs) {
      const pod = podOf(e);
      const list = byPod.get(pod) || [];
      list.push(e);
      byPod.set(pod, list);
    }
    return Array.from(byPod.entries()).sort(
      (a, b) => Number(b[1][0]?.timestamp || 0) - Number(a[1][0]?.timestamp || 0)
    );
  }, [logs, viewMode]);

  const isolatePod = (pod: string) => {
    // Local filter only — typing/filtering here must not leak into the
    // Traces page. selectedService stays a one-way drill-down channel.
    applyPodNow(pod);
  };

  return (
    <div className="p-4 lg:p-8 space-y-4">
      {/* Log Search and Control Bar */}
      <div className="flex flex-col lg:flex-row items-center justify-between gap-4 p-4 rounded-md bg-slate-900/60 border border-slate-800">
        <div className="flex flex-col sm:flex-row items-center gap-3 w-full lg:w-auto flex-1">
          {/* Unified Pod / Service filter combobox (type prefix or pick from live catalog) */}
          <FilterCombobox
            id="logs-pod-filter"
            name="logsPodFilter"
            value={podQuery}
            placeholder="Pod / Service name..."
            ariaLabel="Filter logs by pod or service name"
            clearAriaLabel="Clear pod filter"
            toggleAriaLabel="Show services and pods"
            icon={<Server className="w-3.5 h-3.5" />}
            options={podServiceOptions}
            emptyOptionLabel="All pods / services"
            onChange={(val) => setPodQuery(val)}
            onSelect={(val) => applyPodNow(val)}
            onClear={() => applyPodNow('')}
            className="w-full sm:w-64"
          />

          {/* Seeded from a trace or volume bucket: show it and offer a reset to live window. */}
          {seededRange && (
            <span
              className="inline-flex shrink-0 items-center gap-1.5 rounded-sm border border-slate-700 bg-slate-800 px-2 py-1 text-[10px] font-mono text-slate-300"
              title="Scoped to a specific time slice instead of the live header window"
            >
              {seededRange.label || 'around trace'}
              <span className="text-slate-600">·</span>
              <button
                onClick={resetBucketSelection}
                className="text-cyan-300 hover:text-cyan-200"
                title="Switch back to the live time window"
              >
                live window
              </button>
            </span>
          )}

          {/* Keyword / regex filter combobox with severity/failure presets & recent queries */}
          <FilterCombobox
            id="logs-keyword-filter"
            name="logsKeywordFilter"
            value={filterText}
            placeholder="Search keyword (error, timeout)..."
            ariaLabel="Filter logs by keyword or regex"
            clearAriaLabel="Clear keyword filter"
            toggleAriaLabel="Show keyword presets"
            icon={<Search className="w-3.5 h-3.5" />}
            options={keywordOptions}
            emptyOptionLabel="All log lines"
            onChange={(val) => {
              setFilterText(val);
              resetFilterState();
            }}
            onSelect={(val) => applyKeywordNow(val)}
            onClear={() => applyKeywordNow('')}
            className="w-full sm:w-72"
          />
        </div>

        {/* Right options: view mode, limit, raw toggle */}
        <div className="flex flex-wrap items-center gap-2.5 w-full lg:w-auto justify-end text-xs font-mono">

          <select
            id="logs-limit"
            name="logsLimit"
            aria-label="Number of log lines to load"
            value={limit}
            onChange={(e) => setLimit(Number(e.target.value))}
            className="bg-slate-800 border border-slate-700 rounded-md px-2.5 py-1.5 text-slate-200 focus:border-cyan-500 cursor-pointer"
          >
            <option value={50}>50 lines</option>
            <option value={100}>100 lines</option>
            <option value={250}>250 lines</option>
            <option value={500}>500 lines</option>
          </select>

          {/* View mode: merged timeline vs one section per pod */}
          <ToggleGroup
            label="Log stream grouping"
            className="flex items-center rounded-md border border-[var(--color-control-border)] overflow-hidden"
          >
            <ToggleButton
              pressed={viewMode === 'interleaved'}
              onClick={() => setViewMode('interleaved')}
              className={`whitespace-nowrap px-2.5 py-1.5 text-[11px] font-medium transition ${
                viewMode === 'interleaved'
                  ? 'bg-cyan-500/15 text-cyan-300'
                  : 'bg-slate-800/80 text-slate-400 hover:text-slate-200'
              }`}
              title="Single merged timeline, newest first"
            >
              Interleaved
            </ToggleButton>
            <ToggleButton
              pressed={viewMode === 'byPod'}
              onClick={() => setViewMode('byPod')}
              className={`whitespace-nowrap px-2.5 py-1.5 text-[11px] font-medium transition ${
                viewMode === 'byPod'
                  ? 'bg-cyan-500/15 text-cyan-300'
                  : 'bg-slate-800/80 text-slate-400 hover:text-slate-200'
              }`}
              title="One section per pod, most recently active first"
            >
              By pod
            </ToggleButton>
          </ToggleGroup>

          <ToggleButton
            pressed={rawMode}
            onClick={() => setRawMode(!rawMode)}
            className={`btn-press flex items-center gap-1 px-2.5 py-1.5 rounded-md border text-[11px] font-medium ${
              rawMode
                ? 'bg-cyan-500/15 border-cyan-500/30 text-cyan-300'
                : 'bg-slate-800/80 border-[var(--color-control-border)] text-slate-400 hover:text-slate-200'
            }`}
            title="Toggle Raw JSON format"
          >
            <Code2 className="w-3.5 h-3.5" aria-hidden="true" />
            <span>Raw</span>
          </ToggleButton>

          <IconButton
            label="Refresh logs"
            onClick={() => fetchLogs()}
            className="p-2 bg-slate-800 hover:bg-slate-700 text-slate-300 hover:text-white border border-[var(--color-control-border)]"
            title="Refresh Logs Now"
          >
            <RefreshCw className="w-3.5 h-3.5" aria-hidden="true" />
          </IconButton>
        </div>
      </div>

      {filterFallback && (
        <StatusBanner
          variant="warning"
          className="flex items-start justify-between gap-3 px-3 py-2 rounded-md border border-amber-500/30 bg-amber-500/10 text-[11px] text-amber-200"
        >
          <span>
            No log lines match “{filterFallback.keyword}” — showing the latest {filterFallback.count} lines
            for this service. Errors counted in metrics or traces can be transport-level (status
            codes) that the application never writes to its logs.
          </span>
          <button
            type="button"
            onClick={() => {
              setFilterText('');
              setFilterFallback(null);
            }}
            className="min-h-6 px-1.5 shrink-0 font-semibold text-amber-300 hover:text-amber-100 transition"
          >
            Clear filter
          </button>
        </StatusBanner>
      )}

      {/* Log Volume & Error Spikes Timeline */}
      {volumeError && (
        <div
          role="alert"
          className="px-3 py-2 rounded-md border border-rose-500/40 bg-rose-500/10 text-[11px] font-mono text-rose-200"
        >
          Log volume unavailable: {volumeError}
        </div>
      )}
      {logVolume.length > 0 && (
        <div className="p-3.5 rounded-md border border-slate-800 bg-slate-900/60 font-mono text-xs space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2 text-[11px] text-slate-400">
            <div className="flex flex-wrap items-center gap-4">
              <span className="font-semibold text-slate-300">Log Volume &amp; Spikes</span>
              <span>
                Total: <strong className="text-slate-100">{totalVolumeLogs.toLocaleString()}</strong> lines
              </span>
              <span>
                Errors: <strong className={totalVolumeErrors > 0 ? 'text-rose-400 font-semibold' : 'text-slate-100'}>{totalVolumeErrors.toLocaleString()}</strong>
              </span>
              {totalVolumeLogs > 0 && totalVolumeErrors > 0 && (
                <span className="text-rose-400/80">
                  ({formatErrorRate(totalVolumeErrors / totalVolumeLogs)})
                </span>
              )}
            </div>
            <div className="flex items-center gap-2 text-[10px]">
              {seededRange?.bucketTs ? (
                <>
                  <span className="text-cyan-300">
                    Selected: {seededRange.label}
                  </span>
                  {seededRange.bucketErrors && seededRange.bucketErrors > 0 && !bucketErrorFilterActive ? (
                    <button
                      type="button"
                      onClick={() => {
                        setFilterText('error|fatal|panic|exception');
                        setBucketErrorFilterActive(true);
                      }}
                      className="px-2 py-0.5 rounded-sm border border-rose-500/40 bg-rose-500/15 text-rose-300 hover:bg-rose-500/25 transition-colors"
                      title="Filter log lines to errors/panics/exceptions in this bucket"
                    >
                      Show {seededRange.bucketErrors} error{seededRange.bucketErrors === 1 ? '' : 's'}
                    </button>
                  ) : null}
                  <button
                    type="button"
                    onClick={resetBucketSelection}
                    className="px-2 py-0.5 rounded-sm border border-slate-700 bg-slate-800 text-cyan-300 hover:bg-slate-700 hover:text-cyan-200 transition-colors"
                    title={`Return to full ${timeWindow} live window`}
                  >
                    ← Back to {timeWindow}
                  </button>
                </>
              ) : (
                <span className="text-slate-400">
                  {seededRange ? `Timeline (${seededRange.label || 'around trace'})` : `Timeline (${timeWindow})`}
                </span>
              )}
            </div>
          </div>

          <div className="flex items-end gap-1 h-12 pt-2 border-t border-slate-800/80">
            {logVolume.map((bucket, idx) => {
              const heightPct = Math.max(8, Math.round((bucket.total / maxBucketTotal) * 100));
              const errorPct = bucket.total > 0 ? Math.round((bucket.errors / bucket.total) * 100) : 0;
              // Loki count_over_time(...[step]) buckets are backward-looking:
              // sample timestamp T covers (T - step, T].
              const bucketStartMs = (bucket.timestamp - bucketStepSec) * 1000;
              const bucketEndMs = bucket.timestamp * 1000;
              const timeLabel = `${new Date(bucketStartMs).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' })}–${new Date(bucketEndMs).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' })}`;
              const isSelectedBucket = seededRange?.bucketTs === bucket.timestamp;
              const anyBucketSelected = Boolean(seededRange?.bucketTs);

              return (
                <button
                  key={idx}
                  type="button"
                  onClick={() => {
                    if (isSelectedBucket) {
                      resetBucketSelection();
                      return;
                    }
                    setSeededRange({
                      fromNs: Math.max(0, (bucket.timestamp - bucketStepSec) * 1_000_000_000),
                      toNs: bucket.timestamp * 1_000_000_000,
                      label: timeLabel,
                      bucketTs: bucket.timestamp,
                      bucketErrors: bucket.errors,
                    });
                  }}
                  className={`flex-1 flex flex-col justify-end h-full group relative cursor-pointer transition-opacity ${
                    anyBucketSelected && !isSelectedBucket ? 'opacity-45 hover:opacity-85' : ''
                  }`}
                  title={
                    isSelectedBucket
                      ? `${timeLabel} — ${bucket.total} lines (${bucket.errors} errors). Click again to return to ${timeWindow}.`
                      : `${timeLabel} — ${bucket.total} lines (${bucket.errors} errors). Click to inspect this slice.`
                  }
                  aria-label={`Filter logs for ${timeLabel} (${bucket.total} lines, ${bucket.errors} errors)`}
                  aria-pressed={isSelectedBucket}
                >
                  <div
                    style={{ height: `${heightPct}%` }}
                    className={`w-full rounded-t-sm transition-colors duration-150 flex flex-col justify-between overflow-hidden ${
                      bucket.errors > 0 ? 'bg-slate-700 group-hover:bg-slate-600' : 'bg-cyan-600/50 group-hover:bg-cyan-500/70'
                    } ${isSelectedBucket ? 'ring-2 ring-cyan-400' : ''}`}
                  >
                    {bucket.errors > 0 && (
                      <div
                        style={{ height: `${Math.max(25, errorPct)}%` }}
                        className="w-full bg-rose-600 kv-striped-error border-b border-rose-200/40"
                      />
                    )}
                  </div>
                </button>
              );
            })}
          </div>
        </div>
      )}

      {/* Terminal Logs Viewer */}
      <div className="rounded-md border border-slate-800 bg-[#060a12] overflow-hidden flex flex-col h-[580px]">
        {/* Terminal Header */}
        <div className="px-4 py-2.5 bg-slate-900/90 border-b border-slate-800 flex items-center justify-between text-xs font-mono text-slate-400">
          <span className="font-semibold text-slate-300">
            Pod logs — {activeNamespace}
          </span>

          <div className="flex items-center gap-3 text-[11px]">
            <span>{logs.length} entries</span>
            {logs.length > 0 && (
              <IconButton
                label="Clear current log view"
                onClick={() => setLogs([])}
                className="text-slate-400 hover:text-rose-400"
              >
                <Trash2 className="w-3.5 h-3.5" aria-hidden="true" />
              </IconButton>
            )}
          </div>
        </div>

        {/* Terminal Log Rows — newest first, so the latest entry is where the eye lands */}
        <div
          ref={logContainerRef}
          className="flex-1 overflow-y-auto divide-y divide-slate-800/40 p-2 font-mono"
        >
          {loading ? (
            <div className="h-full flex items-center justify-center">
              <LoadingSpinner message="Loading logs…" size="md" />
            </div>
          ) : error ? (
            <div className="p-8">
              <EmptyState
                title="Log Query Error"
                description={error}
                actionText="Retry"
                onAction={() => fetchLogs()}
              />
            </div>
          ) : logs.length === 0 ? (
            <div className="h-full flex items-center justify-center">
              <EmptyState
                title="No Log Entries Found"
                description={
                  debouncedFilter
                    ? `No lines from ${debouncedPod ? `"${debouncedPod}"` : 'this namespace'} match “${debouncedFilter}” ${seededRange ? `(${seededRange.label || 'selected range'})` : `in the last ${timeWindow}`}.`
                    : `No lines from ${debouncedPod ? `"${debouncedPod}"` : 'this namespace'} were ingested ${seededRange ? `(${seededRange.label || 'selected range'})` : `in the last ${timeWindow}`} — check that the service is emitting logs.`
                }
                actionText={
                  debouncedFilter
                    ? 'Clear keyword'
                    : seededRange
                      ? 'Switch to live window'
                      : 'Refresh'
                }
                onAction={() => {
                  if (debouncedFilter) setFilterText('');
                  else if (seededRange) setSeededRange(null);
                  else fetchLogs();
                }}
              />
            </div>
          ) : groupedByPod ? (
            /* By pod: sections per pod, most recently active first */
            groupedByPod.map(([pod, entries]) => (
              <div key={pod}>
                <div className="sticky top-0 z-10 flex items-center justify-between px-3 py-1.5 bg-slate-900/95 border-b border-slate-800 text-[10px] font-mono text-slate-400 uppercase tracking-wider">
                  <span className="text-slate-300">{pod}</span>
                  <span>{entries.length} entries</span>
                </div>
                {entries.map((entry, idx) => (
                  <LogEntryRow
                    key={idx}
                    entry={entry}
                    rawMode={rawMode}
                    showK8sMetadata={showK8sMetadata}
                    onPodClick={isolatePod}
                  />
                ))}
              </div>
            ))
          ) : (
            logs.map((entry, idx) => (
              <LogEntryRow
                key={idx}
                entry={entry}
                rawMode={rawMode}
                showK8sMetadata={showK8sMetadata}
                onPodClick={isolatePod}
              />
            ))
          )}
        </div>
      </div>
    </div>
  );
};
