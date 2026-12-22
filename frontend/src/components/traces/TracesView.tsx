import React, { useState, useEffect, useMemo, useRef } from 'react';
import { useApp } from '../../context/useApp';
import { api } from '../../services/api';
import { usePolledResource } from '../../hooks/usePolledResource';
import { useUrlQueryState } from '../../hooks/useUrlQueryState';
import { toEpochSecondsRange } from '../../lib/urlState';
import { Trace } from '../../types/api';
import { TraceWaterfall } from './TraceWaterfall';
import { traceDurationMs, traceSpanCount, traceStartNs, traceHasError, isFailingSpan } from '../../lib/trace';
import { formatMs, formatAge } from '../../lib/format';
import { LoadingSpinner } from '../common/LoadingSpinner';
import { EmptyState } from '../common/EmptyState';
import { IconButton } from '../common/IconButton';
import { ToggleButton } from '../common/ToggleButton';
import {
  Search,
  ChevronRight,
  AlertTriangle,
  CheckCircle2,
  XCircle,
  Copy,
  Check,
  X,
  ArrowUpDown,
  ArrowUp,
  ArrowDown,
  Hash,
} from 'lucide-react';

const MIN_DURATIONS = [
  { label: 'Any duration', value: 0 },
  { label: '≥ 10 ms', value: 10 },
  { label: '≥ 50 ms', value: 50 },
  { label: '≥ 100 ms', value: 100 },
  { label: '≥ 500 ms', value: 500 },
];

type TraceSortKey =
  | 'newest'
  | 'oldest'
  | 'duration_desc'
  | 'duration_asc'
  | 'spans_desc'
  | 'spans_asc'
  | 'errors_first';

const SORT_OPTIONS: readonly { label: string; value: TraceSortKey }[] = [
  { label: 'Newest first', value: 'newest' },
  { label: 'Oldest first', value: 'oldest' },
  { label: 'Slowest first', value: 'duration_desc' },
  { label: 'Fastest first', value: 'duration_asc' },
  { label: 'Most spans', value: 'spans_desc' },
  { label: 'Fewest spans', value: 'spans_asc' },
  { label: 'Errors first', value: 'errors_first' },
];

const TRACE_ID_HEX_RE = /^[0-9a-fA-F]{16,32}$/;

function isValidSort(val: string | null): val is TraceSortKey {
  return Boolean(val && SORT_OPTIONS.some((opt) => opt.value === val));
}

export const TracesView: React.FC = () => {
  const {
    activeNamespace,
    timeWindow,
    customRange,
    refreshCount,
    selectedService,
    selectedTraceId,
    setSelectedTraceId,
    traceSeed,
    setTraceSeed,
    navResetCount,
    addToast,
  } = useApp();

  const [urlState, setUrlState] = useUrlQueryState<{
    service: string;
    targetService: string;
    op: string;
    sort: TraceSortKey;
    status: '' | 'error';
    minDur: number;
    limit: number;
  }>({
    service: { defaultValue: '', parse: (v) => v ?? '', serialize: (v) => v || null },
    targetService: { defaultValue: '', parse: (v) => v ?? '', serialize: (v) => v || null },
    op: { defaultValue: '', parse: (v) => v ?? '', serialize: (v) => v || null },
    sort: {
      defaultValue: 'newest',
      parse: (v) => (isValidSort(v) ? v : 'newest'),
      serialize: (v) => (v !== 'newest' ? v : null),
    },
    status: {
      defaultValue: '',
      parse: (v) => (v === 'error' ? 'error' : ''),
      serialize: (v) => (v === 'error' ? 'error' : null),
    },
    minDur: {
      defaultValue: 0,
      parse: (v) => {
        const n = Number(v);
        return MIN_DURATIONS.some((d) => d.value === n) ? n : 0;
      },
      serialize: (v) => (v > 0 ? String(v) : null),
    },
    limit: {
      defaultValue: 25,
      parse: (v) => {
        const n = Number(v);
        return [10, 25, 50].includes(n) ? n : 25;
      },
      serialize: (v) => (v !== 25 ? String(v) : null),
    },
  });

  const limit = urlState.limit;
  const sortBy = urlState.sort;
  const statusFilter = urlState.status;
  const errorsOnly = statusFilter === 'error';
  const minDurMs = urlState.minDur;
  const targetServiceFilter = urlState.targetService;

  // Debounced copies of text inputs so typing doesn't fire one query per keystroke.
  const [serviceFilter, setServiceFilter] = useState<string>(
    () => selectedService || urlState.service,
  );
  const [debouncedService, setDebouncedService] = useState<string>(serviceFilter);
  const [operationFilter, setOperationFilter] = useState<string>(() => urlState.op);
  const [debouncedOperation, setDebouncedOperation] = useState<string>(operationFilter);
  const [traceIdInput, setTraceIdInput] = useState<string>('');
  const [traceIdError, setTraceIdError] = useState<string | null>(null);

  const { data: traces, loading, error, reload: fetchTraces } = usePolledResource<Trace[]>(
    (signal) => {
      const rangeBounds = toEpochSecondsRange(customRange);
      return api.getTraces(
        {
          namespace: activeNamespace || undefined,
          serviceName: debouncedService || undefined,
          targetService: targetServiceFilter || undefined,
          operation: debouncedOperation || undefined,
          sort: sortBy,
          limit,
          window: customRange ? undefined : timeWindow || undefined,
          start: rangeBounds.start,
          end: rangeBounds.end,
          status: statusFilter || undefined,
          minDurationMs: minDurMs > 0 ? minDurMs : undefined,
        },
        signal,
      );
    },
    {
      initialData: [],
      refreshCount,
      deps: [
        debouncedService,
        targetServiceFilter,
        debouncedOperation,
        sortBy,
        limit,
        timeWindow,
        customRange,
        statusFilter,
        minDurMs,
        activeNamespace,
      ],
      enabled: !selectedTraceId,
    }
  );

  // One-shot seed: a cross-view navigation (e.g. topology "Slow traces" or edge drawer) may
  // preset filters. Apply once, then clear.
  useEffect(() => {
    if (!traceSeed) return;
    const patch: Partial<{
      minDur: number;
      status: '' | 'error';
      targetService: string;
    }> = {};
    if (traceSeed.minDurationMs !== undefined) {
      patch.minDur = Math.max(minDurMs, traceSeed.minDurationMs);
    }
    if (traceSeed.status === 'error') {
      patch.status = 'error';
    }
    if (traceSeed.targetService !== undefined) {
      patch.targetService = traceSeed.targetService;
    }
    if (Object.keys(patch).length > 0) {
      setUrlState(patch);
    }
    setTraceSeed(null);
  }, [traceSeed, setTraceSeed, setUrlState, minDurMs]);

  // Service names for the search autocomplete (datalist), from the services API.
  const [serviceNames, setServiceNames] = useState<string[]>([]);

  // Active deep-dive trace
  const [activeTrace, setActiveTrace] = useState<Trace | null>(null);
  const [loadingDetail, setLoadingDetail] = useState<boolean>(false);

  // Which row's trace ID was just copied, so only that row's icon swaps.
  const [copiedId, setCopiedId] = useState<string | null>(null);

  const copyTraceId = (traceId: string) => {
    if (!navigator.clipboard?.writeText) return;
    void navigator.clipboard.writeText(traceId).then(() => {
      setCopiedId(traceId);
      setTimeout(() => setCopiedId((current) => (current === traceId ? null : current)), 2000);
    }).catch(() => {});
  };

  const initialNavResetRef = useRef(navResetCount);

  useEffect(() => {
    if (navResetCount === initialNavResetRef.current) return;
    initialNavResetRef.current = navResetCount;
    setServiceFilter('');
    setDebouncedService('');
    setOperationFilter('');
    setDebouncedOperation('');
    setTraceIdInput('');
    setTraceIdError(null);
    setUrlState({
      service: '',
      targetService: '',
      op: '',
      sort: 'newest',
      status: '',
      minDur: 0,
      limit: 25,
    });
    setActiveTrace(null);
  }, [navResetCount, setUrlState]);

  useEffect(() => {
    const t = setTimeout(() => {
      setDebouncedService(serviceFilter);
      setUrlState({ service: serviceFilter });
    }, 300);
    return () => clearTimeout(t);
  }, [serviceFilter, setUrlState]);

  useEffect(() => {
    const t = setTimeout(() => {
      setDebouncedOperation(operationFilter);
      setUrlState({ op: operationFilter });
    }, 300);
    return () => clearTimeout(t);
  }, [operationFilter, setUrlState]);

  useEffect(() => {
    if (selectedService && selectedService !== serviceFilter) {
      setServiceFilter(selectedService);
      setDebouncedService(selectedService);
      setUrlState({ service: selectedService });
    }
  }, [selectedService, serviceFilter, setUrlState]);

  useEffect(() => {
    const controller = new AbortController();
    api.getServices(activeNamespace, undefined, controller.signal)
      .then((svcs) => {
        if (!controller.signal.aborted) {
          setServiceNames(svcs.map((s) => s.name));
        }
      })
      .catch(() => {});
    return () => controller.abort();
  }, [activeNamespace]);

  const handleTraceIdLookup = (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = traceIdInput.trim();
    if (!trimmed) return;
    if (!TRACE_ID_HEX_RE.test(trimmed)) {
      setTraceIdError('Enter a 16–32 character hex Trace ID.');
      return;
    }
    setTraceIdError(null);
    setSelectedTraceId(trimmed.toLowerCase());
  };

  const toggleHeaderSort = (column: 'time' | 'duration' | 'spans') => {
    if (column === 'time') {
      setUrlState({ sort: sortBy === 'newest' ? 'oldest' : 'newest' });
    } else if (column === 'duration') {
      setUrlState({ sort: sortBy === 'duration_desc' ? 'duration_asc' : 'duration_desc' });
    } else {
      setUrlState({ sort: sortBy === 'spans_desc' ? 'spans_asc' : 'spans_desc' });
    }
  };

  // The two result filters are applied client-side: the fetched set already
  // carries spans (status codes) and durations, so filtering stays instant.
  const displayedTraces = useMemo(
    () =>
      traces.filter((t) => {
        if (errorsOnly && !traceHasError(t)) {
          return false;
        }
        if (minDurMs > 0) {
          const d = traceDurationMs(t);
          if (d === null || d < minDurMs) return false;
        }
        return true;
      }),
    [traces, errorsOnly, minDurMs]
  );

  // Load the requested trace (deep link / list click); a null id closes the
  // waterfall so browser-back works.
  useEffect(() => {
    if (selectedTraceId) {
      loadTraceDetail(selectedTraceId);
    } else {
      setActiveTrace(null);
    }
  }, [selectedTraceId]);

  const loadTraceDetail = async (traceId: string) => {
    setLoadingDetail(true);
    try {
      const data = await api.getTraceDetail(traceId);
      setActiveTrace(data);
    } catch (err: any) {
      addToast('error', `Failed to load trace ${traceId.slice(0, 8)}: ${err.message}`);
      setSelectedTraceId(null);
    } finally {
      setLoadingDetail(false);
    }
  };

  if (activeTrace) {
    return (
      <div className="p-4 lg:p-8">
        <TraceWaterfall
          trace={activeTrace}
          onBack={() => {
            setActiveTrace(null);
            setSelectedTraceId(null);
          }}
        />
      </div>
    );
  }

  return (
    <div className="p-4 lg:p-8 space-y-4">
      {/* Search, Trace ID Lookup & Filter Controls */}
      <div className="flex flex-col gap-3 p-4 rounded-md bg-slate-900/60 border border-slate-800">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-2.5 flex-1 min-w-[260px]">
            <div className="relative w-full sm:w-56">
              <Search className="w-4 h-4 absolute left-3 top-1/2 -translate-y-1/2 text-slate-400" />
              <input
                id="traces-service-filter"
                name="traceServiceFilter"
                type="text"
                list="trace-services"
                placeholder="Filter by service..."
                aria-label="Filter traces by service name"
                value={serviceFilter}
                onChange={(e) => setServiceFilter(e.target.value)}
                className="w-full pl-9 pr-8 py-1.5 rounded-md bg-slate-800/80 border border-slate-700/80 text-xs text-slate-200 placeholder:text-slate-400 focus:border-cyan-500 font-mono"
              />
              {serviceFilter && (
                <IconButton
                  onClick={() => setServiceFilter('')}
                  label="Clear service filter"
                  className="absolute right-1.5 top-1/2 -translate-y-1/2 text-slate-400 hover:text-slate-200"
                >
                  <X className="w-3.5 h-3.5" aria-hidden="true" />
                </IconButton>
              )}
              <datalist id="trace-services">
                {serviceNames.map((name) => (
                  <option key={name} value={name} />
                ))}
              </datalist>
            </div>

            <div className="relative w-full sm:w-56">
              <Search className="w-4 h-4 absolute left-3 top-1/2 -translate-y-1/2 text-slate-400" />
              <input
                id="traces-operation-filter"
                name="traceOperationFilter"
                type="text"
                placeholder="Filter operation (e.g. POST /cart)..."
                aria-label="Filter traces by operation or endpoint"
                value={operationFilter}
                onChange={(e) => setOperationFilter(e.target.value)}
                className="w-full pl-9 pr-8 py-1.5 rounded-md bg-slate-800/80 border border-slate-700/80 text-xs text-slate-200 placeholder:text-slate-400 focus:border-cyan-500 font-mono"
              />
              {operationFilter && (
                <IconButton
                  onClick={() => setOperationFilter('')}
                  label="Clear operation filter"
                  className="absolute right-1.5 top-1/2 -translate-y-1/2 text-slate-400 hover:text-slate-200"
                >
                  <X className="w-3.5 h-3.5" aria-hidden="true" />
                </IconButton>
              )}
            </div>

            <form onSubmit={handleTraceIdLookup} className="flex items-center gap-1.5">
              <div className="relative w-48 sm:w-56">
                <Hash className="w-3.5 h-3.5 absolute left-2.5 top-1/2 -translate-y-1/2 text-slate-400" />
                <input
                  id="traces-id-lookup"
                  name="traceIdLookup"
                  type="text"
                  placeholder="Jump to Trace ID..."
                  aria-label="Jump directly to a Trace ID"
                  value={traceIdInput}
                  onChange={(e) => {
                    setTraceIdInput(e.target.value);
                    if (traceIdError) setTraceIdError(null);
                  }}
                  className="w-full pl-8 pr-2 py-1.5 rounded-md bg-slate-800/80 border border-slate-700/80 text-xs text-slate-200 placeholder:text-slate-400 focus:border-cyan-500 font-mono"
                />
              </div>
              <button
                type="submit"
                className="min-h-7 px-2.5 py-1 rounded-md border border-slate-700 bg-slate-800 text-[11px] font-mono text-slate-200 hover:border-cyan-500/50 hover:text-cyan-200 cursor-pointer"
              >
                Open
              </button>
            </form>
          </div>

          <div className="flex flex-wrap items-center gap-2.5 justify-end text-xs font-mono">
            <ToggleButton
              pressed={errorsOnly}
              onClick={() => setUrlState({ status: errorsOnly ? '' : 'error' })}
              className={`btn-press flex items-center gap-1 px-2.5 py-1.5 rounded-md border text-[11px] font-medium ${
                errorsOnly
                  ? 'bg-rose-500/15 border-rose-500/40 text-rose-300'
                  : 'bg-slate-800/80 border-[var(--color-control-border)] text-slate-400 hover:text-slate-200'
              }`}
              title="Show only traces containing an error span"
            >
              <AlertTriangle className="w-3.5 h-3.5" aria-hidden="true" />
              <span>Errors</span>
            </ToggleButton>

            <select
              id="traces-min-duration"
              name="traceMinDuration"
              aria-label="Minimum trace duration"
              value={minDurMs}
              onChange={(e) => setUrlState({ minDur: Number(e.target.value) })}
              className="bg-slate-800 border border-slate-700 rounded-md px-2.5 py-1.5 text-slate-200 focus:border-cyan-500 cursor-pointer"
              title="Minimum trace duration"
            >
              {MIN_DURATIONS.map((d) => (
                <option key={d.value} value={d.value}>{d.label}</option>
              ))}
            </select>

            <select
              id="traces-sort"
              name="traceSort"
              aria-label="Sort traces"
              value={sortBy}
              onChange={(e) => {
                const val = e.target.value;
                if (isValidSort(val)) setUrlState({ sort: val });
              }}
              className="bg-slate-800 border border-slate-700 rounded-md px-2.5 py-1.5 text-slate-200 focus:border-cyan-500 cursor-pointer"
              title="Sort traces"
            >
              {SORT_OPTIONS.map((opt) => (
                <option key={opt.value} value={opt.value}>{opt.label}</option>
              ))}
            </select>

            <label htmlFor="traces-limit" className="text-slate-400">Limit:</label>
            <select
              id="traces-limit"
              name="traceLimit"
              value={limit}
              onChange={(e) => setUrlState({ limit: Number(e.target.value) })}
              className="bg-slate-800 border border-slate-700 rounded-md px-3 py-1.5 text-slate-200 focus:border-cyan-500 cursor-pointer"
            >
              <option value={10}>10 Traces</option>
              <option value={25}>25 Traces</option>
              <option value={50}>50 Traces</option>
            </select>
          </div>
        </div>

        {(traceIdError || targetServiceFilter) && (
          <div className="flex flex-wrap items-center gap-2 text-[11px] font-mono">
            {targetServiceFilter && (
              <span className="inline-flex items-center gap-1.5 rounded border border-cyan-500/40 bg-cyan-500/10 px-2 py-0.5 text-cyan-200">
                <span>Target: {targetServiceFilter}</span>
                <button
                  type="button"
                  aria-label="Clear target service filter"
                  onClick={() => setUrlState({ targetService: '' })}
                  className="text-cyan-300 hover:text-white cursor-pointer"
                >
                  <X className="w-3 h-3" />
                </button>
              </span>
            )}
            {traceIdError && <span className="text-rose-400">{traceIdError}</span>}
          </div>
        )}
      </div>

      {statusFilter === 'error' && (
        <div className="flex items-center justify-between gap-3 px-3 py-2 rounded-md border border-rose-500/40 bg-rose-500/10 text-[11px] text-rose-200">
          <span>
            Showing only traces Tempo marks as failing for this service — errors at this rate
            usually exist as span/status evidence, not as log lines.
          </span>
          <button
            onClick={() => setUrlState({ status: '' })}
            className="shrink-0 font-semibold text-rose-300 hover:text-rose-100 transition cursor-pointer"
          >
            Show all
          </button>
        </div>
      )}

      {/* Traces List Table */}
      {loading ? (
        <LoadingSpinner message="Loading traces…" size="lg" />
      ) : error ? (
        <EmptyState
          title="Failed to Load Traces"
          description={error}
          actionText="Retry"
          onAction={() => fetchTraces()}
        />
      ) : displayedTraces.length === 0 ? (
        <EmptyState
          title={traces.length > 0 ? 'No Traces Match the Filters' : 'No Traces Found'}
          description={
            traces.length > 0
              ? 'Traces were found in this window, but none match the error/duration filters. Loosen them or widen the time window.'
              : serviceFilter
                ? statusFilter === 'error'
                  ? `No failing traces found for service "${serviceFilter}". The service may have recovered or errors occurred outside this window.`
                  : `No traces found for service "${serviceFilter}". Try clearing the filter.`
                : 'No traces captured in this time window. Make sure the services are receiving traffic.'
          }
          actionText={
            traces.length > 0 || statusFilter === 'error' || minDurMs > 0
              ? 'Reset Filters'
              : serviceFilter
                ? 'Clear Filter'
                : 'Refresh'
          }
          onAction={() => {
            if (traces.length > 0 || statusFilter === 'error' || minDurMs > 0 || debouncedOperation || targetServiceFilter) {
              setOperationFilter('');
              setDebouncedOperation('');
              setUrlState({ status: '', minDur: 0, op: '', targetService: '' });
            } else if (serviceFilter) {
              setServiceFilter('');
            } else {
              fetchTraces();
            }
          }}
        />
      ) : (
        <div className="rounded-md border border-slate-800 bg-slate-900/60 overflow-hidden">
          <div className="overflow-x-auto">
            <table className="w-full text-left text-xs font-mono">
              <thead className="bg-slate-800/60 text-slate-400 border-b border-slate-800 text-[10px] uppercase tracking-wider">
                <tr>
                  <th scope="col" className="p-4 text-center">
                    <span className="sr-only">Status</span>
                  </th>
                  <th
                    scope="col"
                    className="p-4"
                    aria-sort={sortBy === 'newest' ? 'descending' : sortBy === 'oldest' ? 'ascending' : 'none'}
                  >
                    <button
                      type="button"
                      onClick={() => toggleHeaderSort('time')}
                      className="inline-flex items-center gap-1 uppercase tracking-wider hover:text-cyan-300 cursor-pointer"
                    >
                      <span>Time</span>
                      {sortBy === 'newest' ? (
                        <ArrowDown className="w-3 h-3 text-cyan-400" aria-hidden="true" />
                      ) : sortBy === 'oldest' ? (
                        <ArrowUp className="w-3 h-3 text-cyan-400" aria-hidden="true" />
                      ) : (
                        <ArrowUpDown className="w-3 h-3 opacity-50" aria-hidden="true" />
                      )}
                    </button>
                  </th>
                  <th scope="col" className="p-4">Root Service</th>
                  <th scope="col" className="p-4">Operation / Endpoint</th>
                  <th scope="col" className="p-4">Trace ID</th>
                  <th
                    scope="col"
                    className="p-4 text-right"
                    aria-sort={sortBy === 'duration_desc' ? 'descending' : sortBy === 'duration_asc' ? 'ascending' : 'none'}
                  >
                    <button
                      type="button"
                      onClick={() => toggleHeaderSort('duration')}
                      className="inline-flex items-center justify-end gap-1 uppercase tracking-wider hover:text-cyan-300 cursor-pointer"
                    >
                      <span>Duration</span>
                      {sortBy === 'duration_desc' ? (
                        <ArrowDown className="w-3 h-3 text-cyan-400" aria-hidden="true" />
                      ) : sortBy === 'duration_asc' ? (
                        <ArrowUp className="w-3 h-3 text-cyan-400" aria-hidden="true" />
                      ) : (
                        <ArrowUpDown className="w-3 h-3 opacity-50" aria-hidden="true" />
                      )}
                    </button>
                  </th>
                  <th
                    scope="col"
                    className="p-4 text-right"
                    aria-sort={sortBy === 'spans_desc' ? 'descending' : sortBy === 'spans_asc' ? 'ascending' : 'none'}
                  >
                    <button
                      type="button"
                      onClick={() => toggleHeaderSort('spans')}
                      className="inline-flex items-center justify-end gap-1 uppercase tracking-wider hover:text-cyan-300 cursor-pointer"
                    >
                      <span>Spans</span>
                      {sortBy === 'spans_desc' ? (
                        <ArrowDown className="w-3 h-3 text-cyan-400" aria-hidden="true" />
                      ) : sortBy === 'spans_asc' ? (
                        <ArrowUp className="w-3 h-3 text-cyan-400" aria-hidden="true" />
                      ) : (
                        <ArrowUpDown className="w-3 h-3 opacity-50" aria-hidden="true" />
                      )}
                    </button>
                  </th>
                  <th scope="col" className="p-4 text-center">Action</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-800/60">
                {displayedTraces.map((t) => {
                  const startNs = traceStartNs(t);
                  const startMs = startNs !== null ? startNs / 1_000_000 : null;
                  const hasError = traceHasError(t);
                  return (
                  <tr
                    key={t.traceId}
                    onClick={() => setSelectedTraceId(t.traceId)}
                    className="hover:bg-slate-800/40 cursor-pointer transition group"
                  >
                    <td className="p-4 text-center">
                      {hasError ? (
                        <XCircle
                          className="w-4 h-4 text-rose-400 mx-auto"
                          aria-label="Contains an error span"
                          role="img"
                        />
                      ) : (
                        <CheckCircle2
                          className="w-4 h-4 text-emerald-400 mx-auto"
                          aria-label="No error spans"
                          role="img"
                        />
                      )}
                    </td>
                    <td
                      className="p-4 text-slate-300 whitespace-nowrap"
                      title={startMs !== null ? new Date(startMs).toLocaleString() : undefined}
                    >
                      {startMs !== null ? `${formatAge(startMs)} ago` : '—'}
                    </td>
                    <td className="p-4 font-semibold text-cyan-400">
                      <span className="px-2 py-0.5 rounded bg-cyan-500/10 border border-cyan-500/20 text-cyan-300">
                        {t.rootServiceName || 'unknown'}
                      </span>
                      {t.rootInferred && (
                        <span
                          className="ml-1.5 rounded border border-amber-500/30 bg-amber-500/10 px-1.5 py-0.5 text-[9px] font-medium text-amber-300"
                          title="Display root chosen from the earliest visible span; the trace may omit its true entry span."
                        >
                          heuristic
                        </span>
                      )}
                    </td>
                    <td className="p-4 text-slate-200 font-medium max-w-xs">
                      <div className="truncate" title={t.rootTraceName}>
                        {t.rootTraceName || '/'}
                      </div>
                      {(() => {
                        const failure = (t.spans ?? []).find(
                          (s) => s.statusMessage && isFailingSpan(s)
                        );
                        return failure?.statusMessage ? (
                          <div
                            className="mt-1 text-[10px] font-normal text-rose-400/90 truncate"
                            title={failure.statusMessage}
                          >
                            ⚠ {failure.statusMessage}
                          </div>
                        ) : null;
                      })()}
                    </td>
                    <td className="p-4 text-slate-400">
                      <div className="flex items-center gap-1.5 max-w-[200px]">
                        <span className="min-w-0 truncate">{t.traceId}</span>
                        <button
                          onClick={(e) => {
                            e.stopPropagation();
                            copyTraceId(t.traceId);
                          }}
                          className="shrink-0 p-1 rounded-sm hover:text-cyan-400 hover:bg-slate-800 transition"
                          title="Copy Trace ID"
                          aria-label={`Copy trace ID ${t.traceId}`}
                        >
                          {copiedId === t.traceId ? (
                            <Check className="w-3.5 h-3.5 text-emerald-400" />
                          ) : (
                            <Copy className="w-3.5 h-3.5" />
                          )}
                        </button>
                      </div>
                    </td>
                    <td className="p-4 text-right font-bold text-slate-200">
                      {formatMs(traceDurationMs(t))}
                    </td>
                    <td className="p-4 text-right text-slate-400">
                      <span className="px-2 py-0.5 rounded bg-slate-800 text-slate-300 border border-slate-700 text-[11px]">
                        {traceSpanCount(t)}
                      </span>
                    </td>
                    <td className="p-4 text-center">
                      <button
                        onClick={(e) => {
                          e.stopPropagation();
                          setSelectedTraceId(t.traceId);
                        }}
                        className="inline-flex items-center gap-1 px-2.5 py-1 rounded-md bg-cyan-500/10 hover:bg-cyan-500 text-cyan-400 hover:text-slate-950 font-semibold border border-cyan-500/30 transition text-[11px]"
                      >
                        <span>Waterfall</span>
                        <ChevronRight className="w-3.5 h-3.5" />
                      </button>
                    </td>
                  </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {loadingDetail && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60">
          <LoadingSpinner message="Loading spans…" size="lg" />
        </div>
      )}
    </div>
  );
};
