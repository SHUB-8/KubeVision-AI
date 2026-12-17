import React, { useEffect, useMemo, useState } from 'react';
import {
  Activity,
  AlertTriangle,
  ArrowRight,
  Check,
  CheckCircle2,
  GitBranch,
  Layers,
  List,
  Radar,
  Search,
  Server,
  ShieldAlert,
  Terminal,
  X,
} from 'lucide-react';
import { useApp } from '../../context/useApp';
import { api } from '../../services/api';
import { usePolledResource } from '../../hooks/usePolledResource';
import { useUrlQueryState } from '../../hooks/useUrlQueryState';
import { groupIncidentsByRootCause, type IncidentCluster } from '../../lib/incidentGrouping';
import { formatAge, formatErrorRate, formatMs } from '../../lib/format';
import type { Incident, Topology } from '../../types/api';
import { IconButton } from '../common/IconButton';
import { ToggleButton, ToggleGroup } from '../common/ToggleButton';

function formatMeasurement(value?: number, unit?: string): string {
  if (value === undefined || value === null || !Number.isFinite(value)) return '—';
  switch (unit) {
    case 'ratio':
      return formatErrorRate(value);
    case 's':
      return formatMs(value * 1000);
    case 'count':
      return `${Math.round(value)}`;
    default:
      return value.toFixed(2);
  }
}

function relativeTime(iso?: string): string {
  if (!iso) return '—';
  const ts = Date.parse(iso);
  return Number.isNaN(ts) ? '—' : `${formatAge(ts)} ago`;
}

function ruleLabel(rule: string): string {
  switch (rule) {
    case 'error_rate':
      return 'Error Rate';
    case 'latency_p95':
      return 'P95 Latency';
    case 'latency_regression':
      return 'Latency Regression';
    case 'oom_killed':
      return 'OOMKilled';
    case 'pod_crash':
      return 'Pod Crash';
    case 'pod_pending':
      return 'Pod Pending';
    case 'pod_evicted':
      return 'Pod Evicted';
    case 'probe_unhealthy':
      return 'Probe Failing';
    case 'cpu_saturation':
      return 'CPU Saturation';
    case 'memory_saturation':
      return 'Memory Saturation';
    case 'pvc_pending':
      return 'PVC Pending';
    case 'k8s_warning':
      return 'K8s Warning';
    default:
      return rule;
  }
}

export const IncidentsView: React.FC = () => {
  const {
    activeNamespace,
    timeWindow,
    refreshCount,
    setActiveTab,
    openLogs,
    openTraces,
    openServiceView,
    addToast,
  } = useApp();

  const [urlState, setUrlState] = useUrlQueryState<{
    status: 'all' | 'active' | 'acknowledged' | 'resolved';
    severity: 'all' | 'critical' | 'warning';
    q: string;
    view: 'grouped' | 'flat';
  }>({
    status: {
      defaultValue: 'all',
      parse: (v) => (v === 'active' || v === 'acknowledged' || v === 'resolved' ? v : 'all'),
      serialize: (v) => (v !== 'all' ? v : null),
    },
    severity: {
      defaultValue: 'all',
      parse: (v) => (v === 'critical' || v === 'warning' ? v : 'all'),
      serialize: (v) => (v !== 'all' ? v : null),
    },
    q: {
      defaultValue: '',
      parse: (v) => v ?? '',
      serialize: (v) => v || null,
    },
    view: {
      defaultValue: 'grouped',
      parse: (v) => (v === 'flat' ? 'flat' : 'grouped'),
      serialize: (v) => (v === 'flat' ? 'flat' : null),
    },
  });

  const statusFilter = urlState.status;
  const severityFilter = urlState.severity;
  const searchQuery = urlState.q;
  const viewMode = urlState.view;

  const [topology, setTopology] = useState<Topology | null>(null);
  const { data: incidents, setData: setIncidents, loading, error, setError } = usePolledResource<Incident[]>(
    async (signal) => {
      const [incList, topoData] = await Promise.all([
        api.getIncidents({ namespace: activeNamespace || undefined, limit: 250 }, signal),
        api.getTopology(activeNamespace || undefined, timeWindow, signal).catch(() => null),
      ]);
      if (!signal.aborted) {
        setTopology(topoData);
      }
      return incList;
    },
    { initialData: [], refreshCount, deps: [activeNamespace, timeWindow] }
  );
  const [scanning, setScanning] = useState(false);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [bulkBusy, setBulkBusy] = useState(false);
  const [selectedClusterId, setSelectedClusterId] = useState<string | null>(null);

  const handleScanNow = async () => {
    setScanning(true);
    try {
      const res = await api.scanIncidents(activeNamespace || undefined, timeWindow);
      setIncidents(res.incidents ?? []);
      setError(null);
      addToast('success', `Statistical scan complete for ${activeNamespace || 'default'}`);
    } catch (err: any) {
      addToast('error', `Scan failed: ${err.message}`);
    } finally {
      setScanning(false);
    }
  };

  const handleAcknowledge = async (id: string) => {
    setBusyId(id);
    try {
      const updated = await api.acknowledgeIncident(id);
      setIncidents((prev) => prev.map((inc) => (inc.id === id ? updated : inc)));
      addToast('info', 'Incident acknowledged');
    } catch (err: any) {
      addToast('error', `Acknowledge failed: ${err.message}`);
    } finally {
      setBusyId(null);
    }
  };

  const handleResolve = async (id: string) => {
    setBusyId(id);
    try {
      const updated = await api.resolveIncident(id);
      setIncidents((prev) => prev.map((inc) => (inc.id === id ? updated : inc)));
      addToast('success', 'Incident marked resolved');
    } catch (err: any) {
      addToast('error', `Resolve failed: ${err.message}`);
    } finally {
      setBusyId(null);
    }
  };

  const handleBulkClusterAction = async (
    cluster: IncidentCluster,
    action: 'acknowledge' | 'resolve',
  ) => {
    const targets = cluster.allIncidents.filter((inc) =>
      action === 'acknowledge' ? inc.status === 'active' : inc.status !== 'resolved',
    );
    if (targets.length === 0) return;
    setBulkBusy(true);
    try {
      const results = await Promise.allSettled(
        targets.map((inc) =>
          action === 'acknowledge'
            ? api.acknowledgeIncident(inc.id)
            : api.resolveIncident(inc.id),
        ),
      );
      const updatedMap = new Map<string, Incident>();
      let failures = 0;
      results.forEach((res) => {
        if (res.status === 'fulfilled') {
          updatedMap.set(res.value.id, res.value);
        } else {
          failures++;
        }
      });
      if (updatedMap.size > 0) {
        setIncidents((prev) => prev.map((inc) => updatedMap.get(inc.id) ?? inc));
      }
      if (failures === 0) {
        addToast(
          action === 'resolve' ? 'success' : 'info',
          `${action === 'resolve' ? 'Resolved' : 'Acknowledged'} ${updatedMap.size} alert${updatedMap.size === 1 ? '' : 's'} for ${cluster.originService}`,
        );
      } else {
        addToast('warning', `Updated ${updatedMap.size} alert(s); ${failures} failed.`);
      }
    } finally {
      setBulkBusy(false);
    }
  };

  const openTracesForIncident = (inc: Incident) => {
    if (inc.evidence?.traceStatus === 'error') {
      openTraces({ service: inc.service, status: 'error' });
    } else if (inc.evidence?.minDurationMs) {
      openTraces({ service: inc.service, minDurationMs: inc.evidence.minDurationMs });
    } else {
      openTraces({ service: inc.service });
    }
  };

  const openLogsForIncident = (inc: Incident, podOverride?: string) => {
    const firstMs = Date.parse(inc.firstSeenAt);
    const lastMs = Date.parse(inc.lastSeenAt);
    const startMs = Number.isFinite(firstMs) ? firstMs : lastMs;
    const endMs = Number.isFinite(lastMs) ? lastMs : startMs;
    const padMs = 120_000;
    const hasTime = Number.isFinite(startMs) && Number.isFinite(endMs);
    const targetPod = podOverride || inc.evidence?.pod || inc.service;
    const targetSvc = podOverride || inc.service;

    openLogs({
      service: targetSvc,
      pod: targetPod,
      ...(inc.evidence?.logKeyword ? { keyword: inc.evidence.logKeyword } : {}),
      ...(hasTime
        ? {
            fromNs: Math.max(0, (startMs - padMs) * 1_000_000),
            toNs: (endMs + padMs) * 1_000_000,
            label: `${targetSvc} (±2m)`,
          }
        : {}),
    });
  };

  const counts = useMemo(() => {
    let active = 0;
    let criticalActive = 0;
    let acknowledged = 0;
    let resolved = 0;
    for (const inc of incidents) {
      if (inc.status === 'active') {
        active++;
        if (inc.severity === 'critical') criticalActive++;
      } else if (inc.status === 'acknowledged') {
        acknowledged++;
      } else if (inc.status === 'resolved') {
        resolved++;
      }
    }
    return { active, criticalActive, acknowledged, resolved };
  }, [incidents]);

  const filteredIncidents = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    return incidents.filter((inc) => {
      if (statusFilter !== 'all' && inc.status !== statusFilter) return false;
      if (severityFilter !== 'all' && inc.severity !== severityFilter) return false;
      if (
        q &&
        !inc.service.toLowerCase().includes(q) &&
        !inc.title.toLowerCase().includes(q) &&
        !inc.summary.toLowerCase().includes(q) &&
        !inc.rule.toLowerCase().includes(q)
      ) {
        return false;
      }
      return true;
    });
  }, [incidents, statusFilter, severityFilter, searchQuery]);

  const clusters = useMemo(
    () => groupIncidentsByRootCause(filteredIncidents, topology),
    [filteredIncidents, topology],
  );

  useEffect(() => {
    if (clusters.length === 0) {
      setSelectedClusterId(null);
      return;
    }
    if (!selectedClusterId || !clusters.some((c) => c.id === selectedClusterId)) {
      setSelectedClusterId(clusters[0].id);
    }
  }, [clusters, selectedClusterId]);

  const selectedCluster = useMemo(
    () => clusters.find((c) => c.id === selectedClusterId) ?? clusters[0] ?? null,
    [clusters, selectedClusterId],
  );

  const renderIncidentCard = (inc: Incident) => {
    const isCritical = inc.severity === 'critical';
    const isResolved = inc.status === 'resolved';
    const isBusy = busyId === inc.id || bulkBusy;
    const borderClass = isResolved
      ? 'border-slate-800/80 opacity-80'
      : isCritical
        ? 'border-rose-500/40'
        : 'border-amber-500/40';

    return (
      <div
        key={inc.id}
        className={`rounded-md border bg-slate-900/60 p-4 space-y-3 transition-colors ${borderClass}`}
      >
        <div className="flex flex-col md:flex-row md:items-start justify-between gap-3">
          <div className="space-y-1.5 min-w-0">
            <div className="flex flex-wrap items-center gap-2">
              <span
                className={`px-2 py-0.5 rounded-sm border text-[10px] font-mono uppercase font-semibold ${
                  isCritical
                    ? 'bg-rose-500/15 border-rose-500/40 text-rose-300'
                    : 'bg-amber-500/15 border-amber-500/40 text-amber-300'
                }`}
              >
                {inc.severity}
              </span>

              <span
                className={`px-2 py-0.5 rounded-sm border text-[10px] font-mono uppercase ${
                  inc.status === 'active'
                    ? 'bg-rose-500/10 border-rose-500/30 text-rose-200'
                    : inc.status === 'acknowledged'
                      ? 'bg-amber-500/10 border-amber-500/30 text-amber-200'
                      : 'bg-emerald-500/10 border-emerald-500/30 text-emerald-300'
                }`}
              >
                {inc.status}
              </span>

              <span className="px-2 py-0.5 rounded-sm border border-slate-700 bg-slate-800/80 text-[10px] font-mono text-slate-300">
                {ruleLabel(inc.rule)}
              </span>

              <span className="text-xs font-mono text-cyan-300 font-semibold">{inc.service}</span>
            </div>

            <h3 className="text-sm font-semibold text-slate-100">{inc.title}</h3>
            <p className="text-xs text-slate-300 leading-relaxed">{inc.summary}</p>
          </div>

          {/* Measurement & Timestamps */}
          <div className="flex flex-wrap md:flex-col items-start md:items-end gap-x-4 gap-y-1 shrink-0 font-mono text-[11px] text-slate-400">
            {inc.value !== undefined && inc.value > 0 && (
              <div className="text-slate-200">
                <span className="text-slate-400">Measured: </span>
                <span className="font-semibold">{formatMeasurement(inc.value, inc.unit)}</span>
                {inc.threshold !== undefined && inc.threshold > 0 && (
                  <span className="text-slate-400"> / {formatMeasurement(inc.threshold, inc.unit)}</span>
                )}
              </div>
            )}
            <div>
              seen {relativeTime(inc.lastSeenAt)} · {inc.occurrences}x
            </div>
            {inc.resolvedAt ? (
              <div className="text-emerald-400">resolved {relativeTime(inc.resolvedAt)}</div>
            ) : (
              <div>first {relativeTime(inc.firstSeenAt)}</div>
            )}
          </div>
        </div>

        {/* Action / Evidence Bar */}
        <div className="flex flex-wrap items-center justify-between gap-2 pt-2.5 border-t border-slate-800/80">
          <div className="flex flex-wrap items-center gap-1.5 text-xs">
            {inc.category === 'red' && (
              <button
                type="button"
                onClick={() => openTracesForIncident(inc)}
                className="flex items-center gap-1.5 px-2.5 py-1 rounded-md bg-slate-800/80 hover:bg-slate-700 border border-slate-700 text-slate-200 transition-colors cursor-pointer"
              >
                <GitBranch className="w-3.5 h-3.5 text-cyan-400" />
                <span>Traces</span>
              </button>
            )}

            <button
              type="button"
              onClick={() => openLogsForIncident(inc)}
              className="flex items-center gap-1.5 px-2.5 py-1 rounded-md bg-slate-800/80 hover:bg-slate-700 border border-slate-700 text-slate-200 transition-colors cursor-pointer"
            >
              <Terminal className="w-3.5 h-3.5 text-emerald-400" />
              <span>Logs</span>
            </button>

            {inc.evidence?.callerService && inc.evidence.callerService !== inc.service && (
              <button
                type="button"
                onClick={() => openLogsForIncident(inc, inc.evidence?.callerService)}
                title="Caller-observed failure — check upstream caller logs for timeout/dial warnings"
                className="flex items-center gap-1.5 px-2.5 py-1 rounded-md bg-amber-500/15 hover:bg-amber-500/25 border border-amber-500/40 text-amber-200 transition-colors cursor-pointer"
              >
                <Terminal className="w-3.5 h-3.5 text-amber-400" />
                <span>Caller logs ({inc.evidence.callerService})</span>
              </button>
            )}

            {(inc.category === 'pod' || inc.evidence?.source === 'k8s-event') && (
              <button
                type="button"
                onClick={() => setActiveTab('events')}
                className="flex items-center gap-1.5 px-2.5 py-1 rounded-md bg-slate-800/80 hover:bg-slate-700 border border-slate-700 text-slate-200 transition-colors cursor-pointer"
              >
                <Activity className="w-3.5 h-3.5 text-amber-400" />
                <span>K8s Events</span>
              </button>
            )}
          </div>

          {!isResolved && (
            <div className="flex items-center gap-1.5 text-xs">
              {inc.status === 'active' && (
                <button
                  type="button"
                  disabled={isBusy}
                  onClick={() => handleAcknowledge(inc.id)}
                  className="flex items-center gap-1 px-2.5 py-1 rounded-md bg-amber-500/15 hover:bg-amber-500/25 border border-amber-500/40 text-amber-200 transition-colors disabled:opacity-50 cursor-pointer"
                >
                  <Check className="w-3.5 h-3.5" />
                  <span>Acknowledge</span>
                </button>
              )}
              <button
                type="button"
                disabled={isBusy}
                onClick={() => handleResolve(inc.id)}
                className="flex items-center gap-1 px-2.5 py-1 rounded-md bg-emerald-500/15 hover:bg-emerald-500/25 border border-emerald-500/40 text-emerald-200 transition-colors disabled:opacity-50 cursor-pointer"
              >
                <CheckCircle2 className="w-3.5 h-3.5" />
                <span>Resolve</span>
              </button>
            </div>
          )}
        </div>
      </div>
    );
  };

  return (
    <div className="p-4 lg:p-8 space-y-5">
      {/* Summary Strip */}
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
        <div className="rounded-md border border-slate-800 bg-slate-900/60 p-4 flex items-center justify-between">
          <div>
            <div className="text-[11px] font-mono uppercase tracking-wider text-slate-400">Active</div>
            <div className="mt-1 flex items-baseline gap-2">
              <span className={`text-xl font-bold font-mono ${counts.active > 0 ? 'text-rose-400' : 'text-slate-100'}`}>
                {counts.active}
              </span>
              {counts.criticalActive > 0 && (
                <span className="text-xs font-mono text-rose-400">{counts.criticalActive} critical</span>
              )}
            </div>
          </div>
          <ShieldAlert className={`w-5 h-5 ${counts.active > 0 ? 'text-rose-400' : 'text-slate-600'}`} />
        </div>

        <div className="rounded-md border border-slate-800 bg-slate-900/60 p-4 flex items-center justify-between">
          <div>
            <div className="text-[11px] font-mono uppercase tracking-wider text-slate-400">Acknowledged</div>
            <div className="mt-1 text-xl font-bold font-mono text-amber-300">{counts.acknowledged}</div>
          </div>
          <AlertTriangle className={`w-5 h-5 ${counts.acknowledged > 0 ? 'text-amber-400' : 'text-slate-600'}`} />
        </div>

        <div className="rounded-md border border-slate-800 bg-slate-900/60 p-4 flex items-center justify-between">
          <div>
            <div className="text-[11px] font-mono uppercase tracking-wider text-slate-400">Resolved</div>
            <div className="mt-1 text-xl font-bold font-mono text-emerald-300">{counts.resolved}</div>
          </div>
          <CheckCircle2 className="w-5 h-5 text-emerald-500/70" />
        </div>
      </div>

      {/* Controls */}
      <div className="flex flex-col lg:flex-row lg:items-center justify-between gap-3">
        <div className="relative w-full lg:w-80">
          <Search className="w-4 h-4 absolute left-3 top-1/2 -translate-y-1/2 text-slate-400" />
          <input
            type="text"
            value={searchQuery}
            onChange={(e) => setUrlState({ q: e.target.value })}
            placeholder="Filter by service, rule, or message…"
            aria-label="Filter incidents"
            className="w-full pl-9 pr-8 py-2 rounded-md bg-slate-900/80 border border-slate-800 text-xs text-slate-200 placeholder:text-slate-400 focus:border-cyan-500 font-mono"
          />
          {searchQuery && (
            <IconButton
              onClick={() => setUrlState({ q: '' })}
              label="Clear incident search"
              className="absolute right-1.5 top-1/2 -translate-y-1/2 text-slate-400 hover:text-slate-200"
            >
              <X className="w-3.5 h-3.5" aria-hidden="true" />
            </IconButton>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2 text-xs font-mono">
          <ToggleGroup
            label="Incident view grouping"
            className="flex items-center gap-0.5 rounded-md border border-[var(--color-control-border)] bg-slate-900 p-0.5"
          >
            <ToggleButton
              pressed={viewMode === 'grouped'}
              onClick={() => setUrlState({ view: 'grouped' })}
              className={`inline-flex items-center gap-1 px-2.5 py-1 rounded-sm transition-colors cursor-pointer ${
                viewMode === 'grouped'
                  ? 'bg-slate-800 text-cyan-300 font-semibold'
                  : 'text-slate-400 hover:text-slate-200'
              }`}
              title="Group cascading symptoms by root-cause service"
            >
              <Layers className="w-3.5 h-3.5" aria-hidden="true" />
              <span>Grouped</span>
            </ToggleButton>
            <ToggleButton
              pressed={viewMode === 'flat'}
              onClick={() => setUrlState({ view: 'flat' })}
              className={`inline-flex items-center gap-1 px-2.5 py-1 rounded-sm transition-colors cursor-pointer ${
                viewMode === 'flat'
                  ? 'bg-slate-800 text-cyan-300 font-semibold'
                  : 'text-slate-400 hover:text-slate-200'
              }`}
              title="Show every alert as a flat list"
            >
              <List className="w-3.5 h-3.5" aria-hidden="true" />
              <span>Flat</span>
            </ToggleButton>
          </ToggleGroup>

          <ToggleGroup
            label="Filter incidents by status"
            className="flex items-center gap-0.5 rounded-md border border-[var(--color-control-border)] bg-slate-900 p-0.5"
          >
            {(['all', 'active', 'acknowledged', 'resolved'] as const).map((status) => (
              <ToggleButton
                key={status}
                pressed={statusFilter === status}
                onClick={() => setUrlState({ status })}
                className={`px-2.5 py-1 rounded-sm capitalize transition-colors cursor-pointer ${
                  statusFilter === status
                    ? 'bg-slate-800 text-cyan-300 font-semibold'
                    : 'text-slate-400 hover:text-slate-200'
                }`}
              >
                {status}
              </ToggleButton>
            ))}
          </ToggleGroup>

          <select
            value={severityFilter}
            onChange={(e) =>
              setUrlState({ severity: e.target.value as 'all' | 'critical' | 'warning' })
            }
            aria-label="Severity filter"
            className="min-h-6 bg-slate-900 border border-[var(--color-control-border)] rounded-md px-2.5 py-1.5 text-slate-200 focus:border-cyan-500 cursor-pointer"
          >
            <option value="all">All severities</option>
            <option value="critical">Critical only</option>
            <option value="warning">Warning only</option>
          </select>

          <button
            type="button"
            onClick={handleScanNow}
            disabled={scanning}
            className="btn-press flex items-center gap-1.5 px-3 py-1.5 rounded-md bg-cyan-500/15 hover:bg-cyan-500/25 border border-cyan-500/40 text-cyan-300 font-semibold disabled:opacity-50"
          >
            <Radar className={`w-3.5 h-3.5 ${scanning ? 'animate-spin' : ''}`} />
            <span>{scanning ? 'Scanning…' : 'Scan now'}</span>
          </button>
        </div>
      </div>

      {/* Incident Feed */}
      {loading ? (
        <div className="rounded-md border border-slate-800 bg-slate-900/40 p-8 text-center text-xs text-slate-400">
          Loading statistical detections…
        </div>
      ) : error ? (
        <div role="alert" className="rounded-md border border-rose-500/30 bg-rose-500/10 p-4 text-sm text-rose-300">
          Could not load incidents: {error}
        </div>
      ) : filteredIncidents.length === 0 ? (
        <div className="rounded-md border border-slate-800 bg-slate-900/40 p-10 text-center space-y-2">
          <CheckCircle2 className="w-7 h-7 text-emerald-500/80 mx-auto" />
          <p className="text-sm font-medium text-slate-200">
            {incidents.length === 0
              ? `No statistical incidents detected in ${activeNamespace || 'this namespace'}.`
              : 'No incidents match the selected filters.'}
          </p>
          <p className="text-xs text-slate-400 max-w-md mx-auto">
            The detector evaluates RED error/latency thresholds, pod crash/OOM states, resource saturation, PVCs, and recent Kubernetes Warning events on each scan.
          </p>
        </div>
      ) : viewMode === 'flat' ? (
        <div className="space-y-3">
          {filteredIncidents.map(renderIncidentCard)}
        </div>
      ) : (
        <div className="grid grid-cols-1 lg:grid-cols-12 gap-4 items-start">
          {/* Cluster Queue */}
          <div className="lg:col-span-5 space-y-2.5" role="list" aria-label="Root-cause incident clusters">
            {clusters.map((cluster) => {
              const isSelected = selectedCluster?.id === cluster.id;
              const isCritical = cluster.severity === 'critical';
              const allResolved = cluster.unresolvedCount === 0;
              return (
                <button
                  key={cluster.id}
                  type="button"
                  onClick={() => setSelectedClusterId(cluster.id)}
                  aria-pressed={isSelected}
                  className={`w-full text-left rounded-md border p-3.5 transition-colors cursor-pointer space-y-2 ${
                    isSelected
                      ? 'bg-slate-800/80 border-cyan-500/60 ring-1 ring-inset ring-cyan-500/30'
                      : allResolved
                        ? 'bg-slate-900/40 border-slate-800/70 opacity-75 hover:opacity-100'
                        : isCritical
                          ? 'bg-slate-900/60 border-rose-500/30 hover:border-rose-500/50'
                          : 'bg-slate-900/60 border-amber-500/30 hover:border-amber-500/50'
                  }`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-2 min-w-0">
                      <span
                        className={`px-1.5 py-0.5 rounded-sm border text-[10px] font-mono uppercase font-semibold shrink-0 ${
                          allResolved
                            ? 'bg-emerald-500/10 border-emerald-500/30 text-emerald-300'
                            : isCritical
                              ? 'bg-rose-500/15 border-rose-500/40 text-rose-300'
                              : 'bg-amber-500/15 border-amber-500/40 text-amber-300'
                        }`}
                      >
                        {allResolved ? 'resolved' : cluster.severity}
                      </span>
                      <span className="font-mono text-sm font-semibold text-cyan-300 truncate">
                        {cluster.originService}
                      </span>
                    </div>
                    <span className="text-[11px] font-mono text-slate-400 shrink-0 tabular-nums">
                      {cluster.allIncidents.length} alert{cluster.allIncidents.length === 1 ? '' : 's'}
                    </span>
                  </div>

                  {cluster.path.length > 1 && (
                    <div className="flex flex-wrap items-center gap-1 text-[11px] font-mono text-rose-200/90">
                      {cluster.path.map((svc, idx) => (
                        <React.Fragment key={svc}>
                          {idx > 0 && <ArrowRight className="w-3 h-3 text-slate-500 shrink-0" aria-hidden="true" />}
                          <span className={svc === cluster.originService ? 'font-bold text-rose-300' : 'text-slate-300'}>
                            {svc}
                          </span>
                        </React.Fragment>
                      ))}
                    </div>
                  )}

                  <div className="flex items-center justify-between gap-2 text-[11px] font-mono text-slate-400">
                    <span>
                      Blast radius: {cluster.blastRadius} service{cluster.blastRadius === 1 ? '' : 's'}
                    </span>
                    {cluster.latestSeenMs > 0 && (
                      <span>{formatAge(cluster.latestSeenMs)} ago</span>
                    )}
                  </div>
                </button>
              );
            })}
          </div>

          {/* Root Cause Inspector */}
          {selectedCluster && (
            <div className="lg:col-span-7 rounded-md border border-slate-800 bg-slate-900/50 p-4 space-y-4">
              <div className="flex flex-wrap items-start justify-between gap-3 border-b border-slate-800 pb-3.5">
                <div className="space-y-1.5 min-w-0">
                  <div className="text-[10px] font-mono uppercase tracking-wider text-slate-400">
                    Root Cause Inspector
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <h2 className="text-base font-bold font-mono text-cyan-300">
                      {selectedCluster.originService}
                    </h2>
                    <button
                      type="button"
                      onClick={() => openServiceView(selectedCluster.originService)}
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-slate-700 bg-slate-800 text-[11px] font-mono text-slate-200 hover:border-cyan-500/50 hover:text-cyan-200 cursor-pointer"
                    >
                      <Server className="w-3 h-3" aria-hidden="true" />
                      <span>Open Service</span>
                    </button>
                  </div>
                  {selectedCluster.path.length > 1 && (
                    <div className="flex flex-wrap items-center gap-1 text-[11px] font-mono text-slate-300">
                      <span className="text-slate-400">Propagation:</span>
                      {selectedCluster.path.map((svc, idx) => (
                        <React.Fragment key={svc}>
                          {idx > 0 && <ArrowRight className="w-3 h-3 text-slate-500" aria-hidden="true" />}
                          <span className={svc === selectedCluster.originService ? 'text-rose-300 font-semibold' : ''}>
                            {svc}
                          </span>
                        </React.Fragment>
                      ))}
                    </div>
                  )}
                  <div className="text-[11px] font-mono text-slate-400">
                    Affected ({selectedCluster.blastRadius}): {selectedCluster.affectedServices.join(', ')}
                  </div>
                </div>

                {selectedCluster.unresolvedCount > 0 && (
                  <div className="flex items-center gap-1.5 text-xs font-mono shrink-0">
                    {selectedCluster.activeCount > 0 && (
                      <button
                        type="button"
                        disabled={bulkBusy}
                        onClick={() => handleBulkClusterAction(selectedCluster, 'acknowledge')}
                        className="flex items-center gap-1 px-2.5 py-1.5 rounded-md bg-amber-500/15 hover:bg-amber-500/25 border border-amber-500/40 text-amber-200 disabled:opacity-50 cursor-pointer"
                      >
                        <Check className="w-3.5 h-3.5" aria-hidden="true" />
                        <span>Acknowledge all ({selectedCluster.activeCount})</span>
                      </button>
                    )}
                    <button
                      type="button"
                      disabled={bulkBusy}
                      onClick={() => handleBulkClusterAction(selectedCluster, 'resolve')}
                      className="flex items-center gap-1 px-2.5 py-1.5 rounded-md bg-emerald-500/15 hover:bg-emerald-500/25 border border-emerald-500/40 text-emerald-200 disabled:opacity-50 cursor-pointer"
                    >
                      <CheckCircle2 className="w-3.5 h-3.5" aria-hidden="true" />
                      <span>Resolve all ({selectedCluster.unresolvedCount})</span>
                    </button>
                  </div>
                )}
              </div>

              {selectedCluster.rootIncidents.length > 0 ? (
                <div className="space-y-2.5">
                  <div className="text-[10px] font-mono uppercase tracking-wider text-rose-300">
                    Root Cause Signals ({selectedCluster.rootIncidents.length})
                  </div>
                  {selectedCluster.rootIncidents.map(renderIncidentCard)}
                </div>
              ) : (
                <div className="rounded-md border border-slate-800 bg-slate-950/60 p-3 text-xs font-mono text-slate-300 flex flex-wrap items-center justify-between gap-2">
                  <span>
                    Topology points to <strong className="text-cyan-300">{selectedCluster.originService}</strong> as the downstream failing dependency triggering these upstream alerts.
                  </span>
                  <div className="flex items-center gap-1.5">
                    <button
                      type="button"
                      onClick={() => openTraces({ service: selectedCluster.originService, status: 'error' })}
                      className="px-2 py-1 rounded border border-slate-700 bg-slate-800 text-cyan-300 hover:text-cyan-200 cursor-pointer"
                    >
                      Inspect Traces
                    </button>
                    <button
                      type="button"
                      onClick={() => openLogs({ service: selectedCluster.originService })}
                      className="px-2 py-1 rounded border border-slate-700 bg-slate-800 text-emerald-300 hover:text-emerald-200 cursor-pointer"
                    >
                      Inspect Logs
                    </button>
                  </div>
                </div>
              )}

              {selectedCluster.symptomIncidents.length > 0 && (
                <div className="space-y-2.5">
                  <div className="text-[10px] font-mono uppercase tracking-wider text-amber-300">
                    Propagated Symptoms ({selectedCluster.symptomIncidents.length})
                  </div>
                  {selectedCluster.symptomIncidents.map(renderIncidentCard)}
                </div>
              )}
            </div>
          )}
        </div>
      )}

      <div className="text-[11px] font-mono text-[var(--color-text-muted)] pt-1">
        Detector: Go Hub statistical signatures (thresholds configured in Settings). ML screening (Isolation Forest / LSTM) and LangGraph RCA agents are not wired yet.
      </div>
    </div>
  );
};

export default IncidentsView;
