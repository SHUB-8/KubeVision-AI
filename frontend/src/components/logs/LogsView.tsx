import React, { useState, useEffect, useMemo, useRef, useCallback } from 'react';
import { useApp } from '../../context/useApp';
import { api, isAbortError } from '../../services/api';
import { LogEntry, LogVolumeBucket } from '../../types/api';
import { LogEntryRow } from './LogEntryRow';
import { AccessibleCombobox, ComboboxOption } from '../common/AccessibleCombobox';
import { LoadingSpinner } from '../common/LoadingSpinner';
import { EmptyState } from '../common/EmptyState';
import { ToggleButton, ToggleGroup } from '../common/ToggleButton';
import { IconButton } from '../common/IconButton';
import { StatusBanner } from '../common/StatusBanner';
import { formatErrorRate } from '../../lib/format';
import {
  CALLER_FAILURE_LOGQL_FILTER,
  LogSeverity,
  NormalizedLogGroup,
  buildStrictIdentifierRegex,
  classifyLogLevel,
  formatLogsAsCsv,
  formatLogsAsJson,
  formatLogsAsText,
  groupLogEntriesByPattern,
  matchesSuspiciousLog,
  toUnixNanos,
  windowDurationMs,
} from '../../lib/logs';
import { DEFAULT_FAILURE_KEYWORD, LOG_KEYWORD_PRESETS, SUSPICIOUS_LOG_PATTERN } from '../../lib/logPatterns';
import { usePolledResource } from '../../hooks/usePolledResource';
import { useUrlQueryState } from '../../hooks/useUrlQueryState';
import { toEpochSecondsRange } from '../../lib/urlState';
import {
  Search,
  Server,
  RefreshCw,
  Code2,
  Trash2,
  Download,
  Pause,
  Play,
  RotateCcw,
  Radio,
  Layers,
  ChevronRight,
  ChevronDown,
} from 'lucide-react';

const RECENT_KEYWORDS_KEY = 'kubevision.logs.recentKeywords';
const MAX_RECENT_KEYWORDS = 5;
const MAX_UPSTREAM_CALLERS = 5;
const CALLER_FALLBACK_FETCH_LIMIT = 250;
const DNS_SUBDOMAIN_RE = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/;
const SEVERITY_LEVELS: readonly LogSeverity[] = ['ERROR', 'WARN', 'INFO', 'DEBUG'] as const;

function parseNanoTimestamp(ts: string): bigint | null {
  try {
    return /^\d+$/.test(ts) ? BigInt(ts) : null;
  } catch {
    return null;
  }
}

function downloadBlob(content: string, filename: string, mime: string) {
  const blob = new Blob([content], { type: mime });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  URL.revokeObjectURL(url);
}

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
    customRange,
    config,
    selectedService,
    logSeed,
    setLogSeed,
    navResetCount,
  } = useApp();
  const showK8sMetadata = config?.display.showK8sMetadata ?? true;

  const [urlState, setUrlState] = useUrlQueryState<{
    pod: string;
    q: string;
    limit: number;
    view: 'interleaved' | 'byPod';
    raw: boolean;
    dedupe: boolean;
    lvl: LogSeverity[];
  }>({
    pod: { defaultValue: '', parse: (v) => v ?? '', serialize: (v) => v || null },
    q: { defaultValue: '', parse: (v) => v ?? '', serialize: (v) => v || null },
    limit: {
      defaultValue: 100,
      parse: (v) => {
        const n = Number(v);
        return [50, 100, 250, 500].includes(n) ? n : 100;
      },
      serialize: (v) => (v !== 100 ? String(v) : null),
    },
    view: {
      defaultValue: 'interleaved',
      parse: (v) => (v === 'byPod' ? 'byPod' : 'interleaved'),
      serialize: (v) => (v === 'byPod' ? 'byPod' : null),
    },
    raw: {
      defaultValue: false,
      parse: (v) => v === '1' || v === 'true',
      serialize: (v) => (v ? '1' : null),
    },
    dedupe: {
      defaultValue: false,
      parse: (v) => v === '1' || v === 'true',
      serialize: (v) => (v ? '1' : null),
    },
    lvl: {
      defaultValue: [],
      parse: (v) =>
        (v ?? '')
          .split(',')
          .filter((item): item is LogSeverity => (SEVERITY_LEVELS as readonly string[]).includes(item)),
      serialize: (v) => (v.length > 0 ? v.join(',') : null),
    },
  });

  const [logVolume, setLogVolume] = useState<(LogVolumeBucket[] & { stepSec?: number })>([]);
  const [volumeError, setVolumeError] = useState<string | null>(null);

  const [podQuery, setPodQuery] = useState<string>(() => logSeed?.pod ?? selectedService ?? urlState.pod);
  const [filterText, setFilterText] = useState<string>(() => logSeed?.keyword ?? urlState.q);
  const limit = urlState.limit;
  const rawMode = urlState.raw;
  const dedupePatterns = urlState.dedupe;
  const viewMode = urlState.view;
  const selectedLevels = useMemo(() => new Set<LogSeverity>(urlState.lvl), [urlState.lvl]);
  const [bucketErrorFilterActive, setBucketErrorFilterActive] = useState<boolean>(false);
  const [includeCallers, setIncludeCallers] = useState<boolean>(false);
  const [upstreamCallers, setUpstreamCallers] = useState<string[]>([]);
  const [topologyIdentifiers, setTopologyIdentifiers] = useState<string[]>([]);
  const [callerPivotActive, setCallerPivotActive] = useState<boolean>(() => Boolean(logSeed?.callerPivot));
  const [seedIdentifiers, setSeedIdentifiers] = useState<string[]>(() => logSeed?.callerIdentifiers ?? []);
  const [expandedGroupKeys, setExpandedGroupKeys] = useState<Set<string>>(() => new Set());
  const [clearedAtNs, setClearedAtNs] = useState<string | null>(null);
  const [liveTail, setLiveTail] = useState<boolean>(false);
  const [tailPaused, setTailPaused] = useState<boolean>(false);
  const [showExportMenu, setShowExportMenu] = useState<boolean>(false);
  const exportMenuRef = useRef<HTMLDivElement>(null);

  // A keyword seeded by a cross-view pivot ("view error logs") can legitimately
  // match nothing: most services never log transport-level failures. Track that
  // provenance so an empty result falls back cleanly instead of lying.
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
  const [callerFallback, setCallerFallback] = useState<{
    service: string;
    callers: string[];
    count: number;
    mode: 'strict' | 'prose';
  } | null>(null);

  // One-shot seed: a cross-view navigation (e.g. topology "Error logs") may
  // preset the keyword filter. Apply once, then clear so a later manual edit
  // is not overwritten.
  useEffect(() => {
    if (logSeed?.keyword !== undefined) {
      setFilterText(logSeed.keyword);
      setSeedFilter(logSeed.keyword || null);
      setFilterFallback(null);
      setUrlState({ q: logSeed.keyword });
    }
    if (logSeed?.pod !== undefined) {
      setPodQuery(logSeed.pod);
      setUrlState({ pod: logSeed.pod });
    }
    if (logSeed?.callerPivot !== undefined) {
      setCallerPivotActive(Boolean(logSeed.callerPivot));
    }
    if (logSeed?.callerIdentifiers !== undefined) {
      setSeedIdentifiers(logSeed.callerIdentifiers);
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
  }, [logSeed, setLogSeed, setUrlState]);

  // Debounced copies: typing in either input must not fire one backend query
  // per keystroke.
  const [debouncedPod, setDebouncedPod] = useState(podQuery);
  const [debouncedFilter, setDebouncedFilter] = useState(filterText);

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
    setCallerFallback(null);
    setCallerPivotActive(false);
    setSeedIdentifiers([]);
    setExpandedGroupKeys(new Set());
    setSeededRange(null);
    setBucketErrorFilterActive(false);
    setIncludeCallers(false);
    setClearedAtNs(null);
    setLiveTail(false);
    setUrlState({ pod: '', q: '', limit: 100, view: 'interleaved', raw: false, dedupe: false, lvl: [] });
  }, [navResetCount, setUrlState]);

  useEffect(() => {
    const t = setTimeout(() => {
      setDebouncedPod(podQuery);
      setUrlState({ pod: podQuery });
    }, 300);
    return () => clearTimeout(t);
  }, [podQuery, setUrlState]);

  useEffect(() => {
    const t = setTimeout(() => {
      setDebouncedFilter(filterText);
      setUrlState({ q: filterText });
    }, 300);
    return () => clearTimeout(t);
  }, [filterText, setUrlState]);

  useEffect(() => {
    if (!selectedService || logSeed?.pod) return;
    setPodQuery((prev) => (prev === selectedService ? prev : selectedService));
  }, [selectedService, logSeed]);

  useEffect(() => {
    setSeededRange((prev) => (prev?.bucketTs ? null : prev));
  }, [timeWindow, customRange, activeNamespace]);

  useEffect(() => {
    if (!showExportMenu) return;
    const onOutside = (e: MouseEvent) => {
      if (exportMenuRef.current && !exportMenuRef.current.contains(e.target as Node)) {
        setShowExportMenu(false);
      }
    };
    document.addEventListener('mousedown', onOutside);
    return () => document.removeEventListener('mousedown', onOutside);
  }, [showExportMenu]);

  const callerKey = includeCallers ? upstreamCallers.join(',') : '';

  const { data: logs, setData: setLogs, loading, error, reload: fetchLogs } = usePolledResource<LogEntry[]>(
    async (signal) => {
      // Bounds are computed per request so a refetch covers the window ending now.
      const endMs = customRange ? customRange.endMs : Date.now();
      const startMs = customRange ? customRange.startMs : endMs - windowDurationMs(timeWindow);
      const start = seededRange
        ? String(Math.floor(seededRange.fromNs))
        : toUnixNanos(startMs);
      const end = seededRange ? String(Math.floor(seededRange.toNs)) : toUnixNanos(endMs);

      // Keep the full timeWindow histogram intact when zooming into a clicked
      // bucket so the user can see which bar is active, keep seeing error spikes,
      // and click another bar or jump back at any time.
      if (!seededRange?.bucketTs) {
        setVolumeError(null);
        const epochBounds = toEpochSecondsRange(customRange);
        void api.getLogVolume(
          {
            namespace: activeNamespace,
            service: debouncedPod || undefined,
            ...(seededRange
              ? {
                  start: Math.floor(seededRange.fromNs / 1e9),
                  end: Math.ceil(seededRange.toNs / 1e9),
                }
              : epochBounds.start !== undefined && epochBounds.end !== undefined
                ? epochBounds
                : { window: timeWindow }),
          },
          signal,
        ).then((vol) => {
          if (!signal.aborted) setLogVolume(vol);
        }).catch((err: unknown) => {
          if (!signal.aborted && !isAbortError(err)) {
            setVolumeError(err instanceof Error ? err.message : 'Failed to load log volume');
          }
        });
      }

      const callerExtras = includeCallers && upstreamCallers.length > 0 ? upstreamCallers : undefined;
      const data = await api.getLogs(
        {
          namespace: activeNamespace,
          pod: debouncedPod || undefined,
          extraPods: callerExtras,
          filter: debouncedFilter || undefined,
          limit,
          start,
          end,
        },
        signal,
      );
      if (signal.aborted) return [];

      // Explicit caller-error fallback: runs ONLY when invoked from an error/edge pivot
      // or explicit CTA (never on arbitrary free-text 0-hit searches).
      const isExplicitCallerEligible =
        callerPivotActive || (seedFilter !== null && debouncedFilter === DEFAULT_FAILURE_KEYWORD);
      if (data.length === 0 && debouncedPod && isExplicitCallerEligible) {
        let callersToProbe = upstreamCallers;
        let edgeIdentifiers = topologyIdentifiers;
        if (callersToProbe.length === 0) {
          try {
            const topo = await api.getTopology(
              activeNamespace,
              timeWindow,
              signal,
              toEpochSecondsRange(customRange),
            );
            const serviceIds = new Set(
              (topo.nodes ?? []).filter((n) => n.type === 'service').map((n) => n.id),
            );
            const targetService =
              podCatalog.services.find((s) => debouncedPod === s || debouncedPod.startsWith(`${s}-`)) ||
              (serviceIds.has(debouncedPod) ? debouncedPod : '');
            if (targetService) {
              const incomingEdges = (topo.edges ?? [])
                .filter(
                  (e) =>
                    e.target === targetService &&
                    e.source !== targetService &&
                    serviceIds.has(e.source),
                )
                .sort(
                  (a, b) =>
                    (b.errorRate ?? 0) - (a.errorRate ?? 0) ||
                    (b.rate ?? 0) - (a.rate ?? 0),
                )
                .slice(0, MAX_UPSTREAM_CALLERS);
              callersToProbe = Array.from(new Set(incomingEdges.map((e) => e.source)));
              edgeIdentifiers = Array.from(
                new Set(
                  incomingEdges.flatMap((e) => [
                    ...(e.rpcServices ?? []),
                    ...(e.serverAddresses ?? []),
                  ]),
                ),
              );
              if (!signal.aborted && callersToProbe.length > 0) {
                setUpstreamCallers(callersToProbe);
                setTopologyIdentifiers(edgeIdentifiers);
              }
            }
          } catch {
            // Fall through cleanly if topology lookup is unavailable.
          }
        }

        if (!signal.aborted && callersToProbe.length > 0) {
          const probeLimit = Math.max(limit, CALLER_FALLBACK_FETCH_LIMIT);
          const resolvedService =
            podCatalog.services.find((s) => debouncedPod === s || debouncedPod.startsWith(`${s}-`)) ||
            debouncedPod;
          const strictRegex = buildStrictIdentifierRegex([
            resolvedService,
            ...seedIdentifiers,
            ...edgeIdentifiers,
          ]);

          // Stage 1: strict verbatim identifiers pushed into Loki LogQL |~.
          if (strictRegex) {
            const strictRows = await api.getLogs(
              {
                namespace: activeNamespace,
                extraPods: callersToProbe,
                filter: strictRegex,
                limit: probeLimit,
                start,
                end,
              },
              signal,
            );
            if (signal.aborted) return [];
            const suspiciousStrict = strictRows.filter((entry) =>
              matchesSuspiciousLog(entry.line, SUSPICIOUS_LOG_PATTERN),
            );
            const matchedStrict =
              suspiciousStrict.length > 0 ? suspiciousStrict : strictRows;
            if (matchedStrict.length > 0) {
              setFilterFallback(null);
              setCallerFallback({
                service: resolvedService,
                callers: callersToProbe,
                count: matchedStrict.length,
                mode: 'strict',
              });
              return matchedStrict;
            }
          }

          // Stage 2: strict IDs missed (prose-only caller logs) -> fetch caller ERROR/WARN lines + enable pattern grouping.
          const proseRows = await api.getLogs(
            {
              namespace: activeNamespace,
              extraPods: callersToProbe,
              filter: CALLER_FAILURE_LOGQL_FILTER,
              limit: probeLimit,
              start,
              end,
            },
            signal,
          );
          if (signal.aborted) return [];
          const suspiciousProse = proseRows.filter((entry) =>
            matchesSuspiciousLog(entry.line, SUSPICIOUS_LOG_PATTERN),
          );
          if (suspiciousProse.length > 0) {
            setFilterFallback(null);
            setUrlState({ dedupe: true });
            setCallerFallback({
              service: resolvedService,
              callers: callersToProbe,
              count: suspiciousProse.length,
              mode: 'prose',
            });
            return suspiciousProse;
          }
        }

        if (seedFilter && debouncedFilter === seedFilter) {
          const unfiltered = await api.getLogs(
            {
              namespace: activeNamespace,
              pod: debouncedPod || undefined,
              extraPods: callerExtras,
              limit,
              start,
              end,
            },
            signal,
          );
          if (signal.aborted) return [];
          if (unfiltered.length > 0) {
            setCallerFallback(null);
            setFilterFallback({ keyword: debouncedFilter, count: unfiltered.length });
            setSeedFilter(null);
            return unfiltered;
          }
        }
      }
      setCallerFallback(null);
      setFilterFallback(null);
      return data;
    },
    {
      initialData: [],
      refreshCount: liveTail && !tailPaused ? 0 : refreshCount,
      deps: [
        activeNamespace,
        debouncedPod,
        debouncedFilter,
        limit,
        timeWindow,
        customRange,
        seededRange,
        callerKey,
        callerPivotActive,
      ],
    },
  );

  // Incremental 2s Live tail polling while enabled, visible, and on a live window.
  const latestTimestampRef = useRef<string | null>(null);
  useEffect(() => {
    let maxNs: bigint | null = null;
    for (const entry of logs) {
      const parsed = parseNanoTimestamp(entry.timestamp);
      if (parsed !== null && (maxNs === null || parsed > maxNs)) {
        maxNs = parsed;
      }
    }
    latestTimestampRef.current = maxNs !== null ? maxNs.toString() : null;
  }, [logs]);

  useEffect(() => {
    const canTail = liveTail && !tailPaused && customRange === null && seededRange === null;
    if (!canTail) return;

    const controller = new AbortController();
    const tick = async () => {
      if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return;
      const anchor = parseNanoTimestamp(latestTimestampRef.current ?? '');
      const start =
        anchor !== null
          ? (anchor + 1n).toString()
          : toUnixNanos(Date.now() - 10_000);
      const end = toUnixNanos(Date.now());
      try {
        const callerExtras = includeCallers && upstreamCallers.length > 0 ? upstreamCallers : undefined;
        const fresh = await api.getLogs(
          {
            namespace: activeNamespace,
            pod: debouncedPod || undefined,
            extraPods: callerExtras,
            filter: debouncedFilter || undefined,
            limit,
            start,
            end,
          },
          controller.signal,
        );
        if (controller.signal.aborted || fresh.length === 0) return;
        setLogs((prev) => {
          const seen = new Set(prev.map((e) => `${e.timestamp}\0${e.stream}\0${e.line}`));
          const merged = [...fresh.filter((e) => !seen.has(`${e.timestamp}\0${e.stream}\0${e.line}`)), ...prev];
          merged.sort((a, b) => Number(b.timestamp) - Number(a.timestamp));
          return merged.slice(0, limit);
        });
      } catch {
        // Ignore transient tail poll failures so existing log buffer stays intact.
      }
    };

    const interval = setInterval(() => {
      void tick();
    }, 2000);
    return () => {
      clearInterval(interval);
      controller.abort();
    };
  }, [
    liveTail,
    tailPaused,
    customRange,
    seededRange,
    activeNamespace,
    debouncedPod,
    debouncedFilter,
    limit,
    includeCallers,
    upstreamCallers,
    setLogs,
  ]);

  const [podCatalog, setPodCatalog] = useState<{ services: string[]; pods: string[] }>({
    services: [],
    pods: [],
  });
  const [recentKeywords, setRecentKeywords] = useState<string[]>(readRecentKeywords);

  const resetFilterState = () => {
    setSeedFilter(null);
    setFilterFallback(null);
    setCallerFallback(null);
    setCallerPivotActive(false);
    setBucketErrorFilterActive(false);
  };

  const applyKeywordNow = (value: string) => {
    setFilterText(value);
    setDebouncedFilter(value);
    resetFilterState();
  };

  const applyPodNow = useCallback((value: string) => {
    setPodQuery(value);
    setDebouncedPod(value);
    setCallerPivotActive(false);
    setSeedIdentifiers([]);
    if (!value) setIncludeCallers(false);
  }, []);

  useEffect(() => {
    const trimmed = debouncedPod.trim();
    if (!trimmed) {
      setUpstreamCallers([]);
      setTopologyIdentifiers([]);
      setIncludeCallers(false);
      return;
    }
    const controller = new AbortController();
    api
      .getTopology(activeNamespace, timeWindow, controller.signal, toEpochSecondsRange(customRange))
      .then((topo) => {
        if (controller.signal.aborted) return;
        const serviceIds = new Set(
          (topo.nodes ?? [])
            .filter((n) => n.type === 'service')
            .map((n) => n.id),
        );
        const candidates = Array.from(serviceIds);
        for (const s of podCatalog.services) {
          if (!serviceIds.has(s)) candidates.push(s);
        }
        const targetService = candidates.find(
          (s) => trimmed === s || trimmed.startsWith(`${s}-`),
        );
        if (!targetService) {
          setUpstreamCallers([]);
          setTopologyIdentifiers([]);
          return;
        }
        const incomingEdges = (topo.edges ?? [])
          .filter(
            (e) =>
              e.target === targetService &&
              e.source !== targetService &&
              serviceIds.has(e.source),
          )
          .sort(
            (a, b) =>
              (b.errorRate ?? 0) - (a.errorRate ?? 0) ||
              (b.rate ?? 0) - (a.rate ?? 0),
          )
          .slice(0, MAX_UPSTREAM_CALLERS);
        setUpstreamCallers(Array.from(new Set(incomingEdges.map((e) => e.source))));
        setTopologyIdentifiers(
          Array.from(
            new Set(
              incomingEdges.flatMap((e) => [
                ...(e.rpcServices ?? []),
                ...(e.serverAddresses ?? []),
              ]),
            ),
          ),
        );
      })
      .catch((err: unknown) => {
        if (!controller.signal.aborted && !isAbortError(err)) {
          setUpstreamCallers([]);
          setTopologyIdentifiers([]);
        }
      });

    return () => {
      controller.abort();
    };
  }, [activeNamespace, timeWindow, customRange, debouncedPod, podCatalog.services]);

  // Fetch namespace services and pods independently from the current log query so
  // selecting one pod never hides the remaining pods/services from the dropdown.
  useEffect(() => {
    let cancelled = false;
    Promise.allSettled([
      api.getServices(activeNamespace, timeWindow, undefined, toEpochSecondsRange(customRange)),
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
  }, [activeNamespace, timeWindow, customRange]);

  useEffect(() => {
    const trimmed = debouncedFilter.trim();
    if (!trimmed || LOG_KEYWORD_PRESETS.some((p) => p.value === trimmed)) return;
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
      .filter((k) => !LOG_KEYWORD_PRESETS.some((p) => p.value === k))
      .map((k) => ({
        group: 'Recent',
        value: k,
        label: k,
      }));
    return [...LOG_KEYWORD_PRESETS, ...recentItems];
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

  // Filter out lines below clearedAtNs watermark without throwing away fetched history.
  const visibleAfterClear = useMemo(() => {
    const clearNano = clearedAtNs ? parseNanoTimestamp(clearedAtNs) : null;
    if (clearNano === null) return logs;
    return logs.filter((entry) => {
      const entryNano = parseNanoTimestamp(entry.timestamp);
      return entryNano !== null && entryNano >= clearNano;
    });
  }, [logs, clearedAtNs]);

  const severityCounts = useMemo(() => {
    const counts: Record<LogSeverity, number> = { ERROR: 0, WARN: 0, INFO: 0, DEBUG: 0 };
    for (const entry of visibleAfterClear) {
      counts[classifyLogLevel(entry.line, rawMode)]++;
    }
    return counts;
  }, [visibleAfterClear, rawMode]);

  const filteredLogs = useMemo(() => {
    if (selectedLevels.size === 0) return visibleAfterClear;
    return visibleAfterClear.filter((entry) =>
      selectedLevels.has(classifyLogLevel(entry.line, rawMode)),
    );
  }, [visibleAfterClear, selectedLevels, rawMode]);

  // "By pod" grouping: one section per pod, most recently active pod first.
  const groupedByPod = useMemo(() => {
    if (viewMode !== 'byPod' || dedupePatterns) return null;
    const byPod = new Map<string, LogEntry[]>();
    for (const e of filteredLogs) {
      const pod = podOf(e);
      const list = byPod.get(pod) || [];
      list.push(e);
      byPod.set(pod, list);
    }
    return Array.from(byPod.entries()).sort(
      (a, b) => Number(b[1][0]?.timestamp || 0) - Number(a[1][0]?.timestamp || 0)
    );
  }, [filteredLogs, viewMode, dedupePatterns]);

  const groupedPatterns = useMemo<NormalizedLogGroup[]>(() => {
    if (!dedupePatterns) return [];
    return groupLogEntriesByPattern(filteredLogs, rawMode);
  }, [filteredLogs, dedupePatterns, rawMode]);

  const togglePatternSamples = (key: string) => {
    setExpandedGroupKeys((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  const toggleSeverityLevel = useCallback(
    (level: LogSeverity) => {
      const next = new Set(selectedLevels);
      if (next.has(level)) {
        next.delete(level);
      } else {
        next.add(level);
      }
      setUrlState({ lvl: Array.from(next) });
    },
    [selectedLevels, setUrlState],
  );

  const handleClearWatermark = () => {
    let maxNs: bigint | null = null;
    for (const entry of logs) {
      const parsed = parseNanoTimestamp(entry.timestamp);
      if (parsed !== null && (maxNs === null || parsed > maxNs)) {
        maxNs = parsed;
      }
    }
    const watermark = maxNs !== null ? (maxNs + 1n).toString() : toUnixNanos(Date.now());
    setClearedAtNs(watermark);
  };

  const handleExportLogs = (format: 'txt' | 'json' | 'csv') => {
    setShowExportMenu(false);
    if (filteredLogs.length === 0) return;
    const stamp = new Date().toISOString().replace(/[:.]/g, '-');
    const prefix = `kubevision-logs-${activeNamespace || 'all'}-${stamp}`;
    if (format === 'txt') {
      downloadBlob(formatLogsAsText(filteredLogs), `${prefix}.txt`, 'text/plain;charset=utf-8');
    } else if (format === 'json') {
      downloadBlob(formatLogsAsJson(filteredLogs), `${prefix}.json`, 'application/json;charset=utf-8');
    } else {
      downloadBlob(formatLogsAsCsv(filteredLogs), `${prefix}.csv`, 'text/csv;charset=utf-8');
    }
  };

  const isolatePod = useCallback((pod: string) => {
    // Local filter only — typing/filtering here must not leak into the
    // Traces page. selectedService stays a one-way drill-down channel.
    applyPodNow(pod);
  }, [applyPodNow]);

  return (
    <div className="flex-1 min-h-0 flex flex-col p-4 lg:px-8 lg:py-4 gap-3 overflow-hidden">
      {/* Log Search and Control Bar */}
      <div className="flex flex-col lg:flex-row items-center justify-between gap-4 p-4 rounded-md bg-slate-900/60 border border-slate-800">
        <div className="flex flex-col sm:flex-row items-center gap-3 w-full lg:w-auto flex-1">
          {/* Unified Pod / Service filter combobox (type prefix or pick from live catalog) */}
          <AccessibleCombobox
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
            onChange={(val) => {
              setPodQuery(val);
              setCallerPivotActive(false);
              setSeedIdentifiers([]);
              if (!val) setIncludeCallers(false);
            }}
            onSelect={(val) => applyPodNow(val)}
            onClear={() => applyPodNow('')}
            className="w-full sm:w-64"
          />

          {upstreamCallers.length > 0 && (
            <ToggleButton
              pressed={includeCallers}
              onClick={() => setIncludeCallers((v) => !v)}
              className={`btn-press shrink-0 px-2.5 py-1.5 rounded-md border text-[11px] font-mono transition ${
                includeCallers
                  ? 'bg-cyan-500/15 border-cyan-500/40 text-cyan-300'
                  : 'bg-slate-800/80 border-slate-700 text-slate-300 hover:text-white'
              }`}
              title={`Include logs from upstream caller services: ${upstreamCallers.join(', ')}`}
            >
              + Callers ({upstreamCallers.length === 1 ? upstreamCallers[0] : upstreamCallers.length})
            </ToggleButton>
          )}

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
          <AccessibleCombobox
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

        {/* Right options: live tail, view mode, limit, raw toggle, export */}
        <div className="flex flex-wrap items-center gap-2 w-full lg:w-auto justify-end text-xs font-mono">
          <div className="flex items-center gap-1">
            <ToggleButton
              pressed={liveTail}
              disabled={customRange !== null || seededRange !== null}
              onClick={() => {
                setLiveTail((v) => !v);
                setTailPaused(false);
              }}
              className={`btn-press flex items-center gap-1.5 px-2.5 py-1.5 rounded-md border text-[11px] font-medium disabled:opacity-40 ${
                liveTail
                  ? 'bg-emerald-500/15 border-emerald-500/40 text-emerald-300'
                  : 'bg-slate-800/80 border-[var(--color-control-border)] text-slate-300 hover:text-white'
              }`}
              title={
                customRange !== null || seededRange !== null
                  ? 'Live tail requires a live relative window'
                  : 'Tail new log lines every 2 seconds'
              }
            >
              <Radio className={`w-3.5 h-3.5 ${liveTail && !tailPaused ? 'animate-pulse text-emerald-400' : ''}`} aria-hidden="true" />
              <span>{liveTail ? 'Live · 2s' : 'Live'}</span>
            </ToggleButton>
            {liveTail && (
              <IconButton
                label={tailPaused ? 'Resume live tail' : 'Pause live tail'}
                onClick={() => setTailPaused((p) => !p)}
                className="p-1.5 bg-slate-800 border border-[var(--color-control-border)] text-slate-300 hover:text-white"
              >
                {tailPaused ? <Play className="w-3.5 h-3.5" aria-hidden="true" /> : <Pause className="w-3.5 h-3.5" aria-hidden="true" />}
              </IconButton>
            )}
          </div>

          <select
            id="logs-limit"
            name="logsLimit"
            aria-label="Number of log lines to load"
            value={limit}
            onChange={(e) => setUrlState({ limit: Number(e.target.value) })}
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
              onClick={() => setUrlState({ view: 'interleaved' })}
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
              onClick={() => setUrlState({ view: 'byPod' })}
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
            onClick={() => setUrlState({ raw: !rawMode })}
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

          <ToggleButton
            pressed={dedupePatterns}
            onClick={() => setUrlState({ dedupe: !dedupePatterns })}
            className={`btn-press flex items-center gap-1 px-2.5 py-1.5 rounded-md border text-[11px] font-medium ${
              dedupePatterns
                ? 'bg-cyan-500/15 border-cyan-500/30 text-cyan-300'
                : 'bg-slate-800/80 border-[var(--color-control-border)] text-slate-400 hover:text-slate-200'
            }`}
            title="Collapse repeated log errors with varying IDs/numbers into pattern groups"
          >
            <Layers className="w-3.5 h-3.5" aria-hidden="true" />
            <span>Group</span>
          </ToggleButton>

          <div className="relative" ref={exportMenuRef}>
            <button
              type="button"
              disabled={filteredLogs.length === 0}
              onClick={() => setShowExportMenu((o) => !o)}
              aria-expanded={showExportMenu}
              aria-haspopup="menu"
              className="min-h-7 flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--color-control-border)] bg-slate-800/80 text-[11px] font-medium text-slate-300 hover:text-white disabled:opacity-40 cursor-pointer"
              title="Export visible log lines"
            >
              <Download className="w-3.5 h-3.5" aria-hidden="true" />
              <span>Export</span>
            </button>
            {showExportMenu && (
              <div
                role="menu"
                className="kv-popover-tr absolute right-0 mt-1 w-32 rounded-md border border-[var(--color-control-border)] bg-slate-900 py-1 shadow-xl z-50"
              >
                {(['txt', 'json', 'csv'] as const).map((fmt) => (
                  <button
                    key={fmt}
                    type="button"
                    role="menuitem"
                    onClick={() => handleExportLogs(fmt)}
                    className="w-full px-3 py-1.5 text-left text-[11px] font-mono text-slate-200 hover:bg-slate-800 hover:text-cyan-300 uppercase cursor-pointer"
                  >
                    Export .{fmt}
                  </button>
                ))}
              </div>
            )}
          </div>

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

      {/* Severity Filter Pills */}
      <div className="flex flex-wrap items-center justify-between gap-2 px-1 shrink-0">
        <div role="group" aria-label="Filter logs by severity" className="flex flex-wrap items-center gap-1.5 text-[11px] font-mono">
          {SEVERITY_LEVELS.map((lvl) => {
            const active = selectedLevels.has(lvl);
            const count = severityCounts[lvl];
            const palette =
              lvl === 'ERROR'
                ? active
                  ? 'bg-rose-500/20 border-rose-500/50 text-rose-200'
                  : 'border-slate-700 bg-slate-900/70 text-rose-300/90 hover:border-rose-500/40'
                : lvl === 'WARN'
                  ? active
                    ? 'bg-amber-500/20 border-amber-500/50 text-amber-200'
                    : 'border-slate-700 bg-slate-900/70 text-amber-300/90 hover:border-amber-500/40'
                  : lvl === 'DEBUG'
                    ? active
                      ? 'bg-slate-700 border-slate-500 text-slate-100'
                      : 'border-slate-700 bg-slate-900/70 text-slate-400 hover:border-slate-500'
                    : active
                      ? 'bg-cyan-500/20 border-cyan-500/50 text-cyan-200'
                      : 'border-slate-700 bg-slate-900/70 text-cyan-300/90 hover:border-cyan-500/40';
            return (
              <ToggleButton
                key={lvl}
                pressed={active}
                onClick={() => toggleSeverityLevel(lvl)}
                className={`min-h-6 inline-flex items-center gap-1.5 rounded-sm border px-2 py-0.5 transition cursor-pointer ${palette}`}
              >
                <span>{lvl}</span>
                <span className="tabular-nums text-[10px] opacity-80">{count}</span>
              </ToggleButton>
            );
          })}
          {selectedLevels.size > 0 && (
            <button
              type="button"
              onClick={() => setUrlState({ lvl: [] })}
              className="min-h-6 px-2 text-[11px] text-cyan-300 hover:text-cyan-200 cursor-pointer"
            >
              All levels
            </button>
          )}
        </div>
      </div>

      {callerFallback && (
        <StatusBanner
          variant="warning"
          className="flex items-start justify-between gap-3 px-3 py-2 rounded-md border border-amber-500/30 bg-amber-500/10 text-[11px] text-amber-200"
        >
          <span>
            {callerFallback.mode === 'prose'
              ? `Showing ${callerFallback.count} upstream caller error(s) from ${callerFallback.callers.join(', ')} — no exact service/trace reference for "${callerFallback.service}" was found in logs.`
              : `“${callerFallback.service}” emitted no matching error lines — showing ${callerFallback.count} caller log(s) referencing it (from ${callerFallback.callers.join(', ')}).`}
          </span>
          <button
            type="button"
            onClick={() => {
              setFilterText('');
              setDebouncedFilter('');
              setSeedFilter(null);
              setCallerPivotActive(false);
              setCallerFallback(null);
            }}
            className="min-h-6 px-1.5 shrink-0 font-semibold text-amber-300 hover:text-amber-100 transition cursor-pointer"
          >
            Show service logs
          </button>
        </StatusBanner>
      )}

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
      <div className="rounded-md border border-slate-800 bg-surface-terminal overflow-hidden flex flex-col flex-1 min-h-[280px]">
        {/* Terminal Header */}
        <div className="px-4 py-2.5 bg-slate-900/90 border-b border-slate-800 flex items-center justify-between text-xs font-mono text-slate-400 shrink-0">
          <span className="font-semibold text-slate-300">
            Pod logs — {activeNamespace}
          </span>

          <div className="flex items-center gap-3 text-[11px]">
            <span>
              {dedupePatterns
                ? `${groupedPatterns.length} patterns (${filteredLogs.length} lines)`
                : `${filteredLogs.length}${filteredLogs.length !== logs.length ? ` / ${logs.length}` : ''} entries`}
            </span>
            {clearedAtNs !== null && (
              <button
                type="button"
                onClick={() => setClearedAtNs(null)}
                className="min-h-6 inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-800 px-2 text-cyan-300 hover:text-cyan-200 cursor-pointer"
                title="Show previously cleared log lines again"
              >
                <RotateCcw className="w-3 h-3" aria-hidden="true" />
                <span>Reset clear</span>
              </button>
            )}
            {visibleAfterClear.length > 0 && (
              <IconButton
                label="Clear logs up to now"
                onClick={handleClearWatermark}
                className="text-slate-400 hover:text-rose-400"
              >
                <Trash2 className="w-3.5 h-3.5" aria-hidden="true" />
              </IconButton>
            )}
          </div>
        </div>

        {/* Terminal Log Rows — newest first, so the latest entry is where the eye lands */}
        <div className="flex-1 overflow-y-auto divide-y divide-slate-800/40 p-2 font-mono">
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
          ) : filteredLogs.length === 0 ? (
            <div className="h-full flex items-center justify-center">
              <EmptyState
                title="No Log Entries Found"
                description={
                  clearedAtNs !== null && logs.length > 0
                    ? 'Logs up to your clear watermark are hidden. Wait for new lines or reset the clear marker.'
                    : selectedLevels.size > 0 && visibleAfterClear.length > 0
                      ? 'No lines match the selected severity filters.'
                      : debouncedFilter
                        ? `No lines from ${debouncedPod ? `"${debouncedPod}"` : 'this namespace'} match “${debouncedFilter}” ${seededRange ? `(${seededRange.label || 'selected range'})` : `in the last ${timeWindow}`}.`
                        : `No lines from ${debouncedPod ? `"${debouncedPod}"` : 'this namespace'} were ingested ${seededRange ? `(${seededRange.label || 'selected range'})` : `in the last ${timeWindow}`} — check that the service is emitting logs.`
                }
                actionText={
                  clearedAtNs !== null && logs.length > 0
                    ? 'Reset clear'
                    : selectedLevels.size > 0 && visibleAfterClear.length > 0
                      ? upstreamCallers.length > 0 && !includeCallers && (selectedLevels.has('ERROR') || selectedLevels.has('WARN'))
                        ? `Check caller errors (${upstreamCallers.slice(0, 2).join(', ')})`
                        : 'Show all levels'
                      : debouncedFilter
                        ? 'Clear keyword'
                        : seededRange
                          ? 'Switch to live window'
                          : 'Refresh'
                }
                onAction={() => {
                  if (clearedAtNs !== null && logs.length > 0) setClearedAtNs(null);
                  else if (selectedLevels.size > 0 && visibleAfterClear.length > 0) {
                    if (upstreamCallers.length > 0 && !includeCallers && (selectedLevels.has('ERROR') || selectedLevels.has('WARN'))) {
                      setUrlState({ lvl: [] });
                      setCallerPivotActive(true);
                      setFilterText(DEFAULT_FAILURE_KEYWORD);
                      setDebouncedFilter(DEFAULT_FAILURE_KEYWORD);
                    } else {
                      setUrlState({ lvl: [] });
                    }
                  }
                  else if (debouncedFilter) setFilterText('');
                  else if (seededRange) setSeededRange(null);
                  else fetchLogs();
                }}
              />
            </div>
          ) : dedupePatterns ? (
            <div className="divide-y divide-slate-800/50">
              {groupedPatterns.map((group) => {
                const isExpanded = expandedGroupKeys.has(group.key);
                const levelStyle =
                  group.level === 'ERROR'
                    ? 'text-rose-400 bg-rose-500/10 border-rose-500/30 font-bold'
                    : group.level === 'WARN'
                      ? 'text-amber-400 bg-amber-500/10 border-amber-500/30'
                      : group.level === 'DEBUG'
                        ? 'text-slate-400 bg-slate-800 border-slate-700'
                        : 'text-cyan-400 bg-cyan-500/10 border-cyan-500/20';
                const tsNum = Number(group.latestTimestamp);
                const timeText =
                  Number.isFinite(tsNum) && tsNum > 0
                    ? new Date(tsNum > 1e15 ? tsNum / 1e6 : tsNum).toLocaleTimeString()
                    : 'Recent';
                return (
                  <div key={group.key} className="bg-slate-950/40">
                    <div className="flex items-start gap-2.5 px-3 py-2 text-xs hover:bg-slate-800/40">
                      <button
                        type="button"
                        onClick={() => togglePatternSamples(group.key)}
                        aria-expanded={isExpanded}
                        className="mt-0.5 text-slate-400 hover:text-cyan-300 cursor-pointer shrink-0"
                        title={isExpanded ? 'Hide raw sample lines' : 'Show raw sample lines'}
                      >
                        {isExpanded ? (
                          <ChevronDown className="w-3.5 h-3.5" aria-hidden="true" />
                        ) : (
                          <ChevronRight className="w-3.5 h-3.5" aria-hidden="true" />
                        )}
                      </button>
                      <span className="text-slate-400 text-[10px] whitespace-nowrap shrink-0 pt-0.5">
                        {timeText}
                      </span>
                      <span className={`px-1.5 py-0.2 text-[9px] rounded border uppercase shrink-0 ${levelStyle}`}>
                        {group.level}
                      </span>
                      <span
                        className="px-1.5 py-0.2 text-[10px] rounded border border-cyan-500/40 bg-cyan-500/15 text-cyan-200 font-semibold tabular-nums shrink-0"
                        title={`${group.count} matching occurrences collapsed`}
                      >
                        ×{group.count}
                      </span>
                      <span className="px-1.5 py-0.2 text-[10px] rounded bg-slate-800 border border-slate-700 text-slate-300 shrink-0 max-w-[140px] truncate" title={group.pods.join(', ')}>
                        {group.pods[0]}
                        {group.pods.length > 1 ? ` +${group.pods.length - 1}` : ''}
                      </span>
                      <span className="min-w-0 flex-1 break-words text-slate-200">
                        {group.patternText}
                      </span>
                    </div>
                    {isExpanded && (
                      <div className="pl-7 border-t border-slate-800/60 bg-slate-950/70">
                        {group.samples.map((sample, sIdx) => (
                          <LogEntryRow
                            key={`${sample.timestamp}-${sIdx}`}
                            entry={sample}
                            rawMode={rawMode}
                            showK8sMetadata={showK8sMetadata}
                            onPodClick={isolatePod}
                          />
                        ))}
                      </div>
                    )}
                  </div>
                );
              })}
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
                    key={`${entry.timestamp}-${idx}`}
                    entry={entry}
                    rawMode={rawMode}
                    showK8sMetadata={showK8sMetadata}
                    onPodClick={isolatePod}
                  />
                ))}
              </div>
            ))
          ) : (
            filteredLogs.map((entry, idx) => (
              <LogEntryRow
                key={`${entry.timestamp}-${idx}`}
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
