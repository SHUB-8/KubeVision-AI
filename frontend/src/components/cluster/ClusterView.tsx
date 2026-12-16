import React, { useState, useMemo } from 'react';
import { useApp } from '../../context/useApp';
import { api } from '../../services/api';
import { usePolledResource } from '../../hooks/usePolledResource';
import { ClusterInfo, PodInfo } from '../../types/api';
import { formatAge, formatCores, formatBytes } from '../../lib/format';
import { PodDetailModal } from './PodDetailModal';
import { StatusBadge } from '../common/StatusBadge';
import { LoadingSpinner } from '../common/LoadingSpinner';
import { EmptyState } from '../common/EmptyState';
import { Tabs, TabPanel } from '../common/Tabs';
import { IconButton } from '../common/IconButton';
import { ThresholdValue } from '../common/ThresholdValue';
import {
  Cpu,
  Search,
  Terminal,
  Database,
  HardDrive,
  X,
} from 'lucide-react';

export const ClusterView: React.FC = () => {
  const { activeNamespace, refreshCount, config, openLogs } = useApp();
  const cpuWarn = config?.thresholds.cpuWarning ?? 0.7;
  const cpuCrit = config?.thresholds.cpuCritical ?? 0.9;
  const memWarn = config?.thresholds.memoryWarning ?? 0.7;
  const memCrit = config?.thresholds.memoryCritical ?? 0.9;

  const { data: clusterInfo, loading, error, reload: handleRetry } = usePolledResource<ClusterInfo | null>(
    (signal) => api.getClusterInfo(activeNamespace, signal),
    { initialData: null, refreshCount, deps: [activeNamespace] }
  );

  const [searchQuery, setSearchQuery] = useState<string>('');
  const [statusFilter, setStatusFilter] = useState<string>('all');
  const [selectedPod, setSelectedPod] = useState<PodInfo | null>(null);
  const [subTab, setSubTab] = useState<'pods' | 'storage'>('pods');

  const pods = useMemo(() => clusterInfo?.pods ?? [], [clusterInfo]);

  const filteredPods = useMemo(() => {
    return pods.filter((p) => {
      const matchesSearch =
        p.name.toLowerCase().includes(searchQuery.toLowerCase()) ||
        (p.ip && p.ip.includes(searchQuery));

      if (!matchesSearch) return false;

      if (statusFilter === 'running') return p.status === 'Running' && p.ready;
      if (statusFilter === 'restarted') return p.restarts > 0;
      if (statusFilter === 'issues') return p.status !== 'Running' || !p.ready || p.restarts > 0;

      return true;
    });
  }, [pods, searchQuery, statusFilter]);

  const totalRestarts = useMemo(
    () => pods.reduce((acc, p) => acc + p.restarts, 0),
    [pods]
  );
  const readyPods = useMemo(
    () => pods.filter((p) => p.status === 'Running' && p.ready).length,
    [pods]
  );

  const handleOpenPodLogs = (pod: PodInfo) => {
    openLogs({ service: null, pod: pod.name });
  };

  return (
    <div className="p-4 lg:p-8 space-y-4">
      {/* Summary strip — cluster identity & resource usage */}
      <div className="flex flex-wrap items-center gap-x-6 gap-y-2 px-4 py-2.5 rounded-md border border-slate-800 bg-slate-900/60 text-xs">
        <span className="text-slate-400">
          Pods ready
          <span className={`ml-1.5 font-mono ${readyPods < pods.length ? 'text-amber-400' : 'text-slate-100'}`}>
            {readyPods}/{pods.length}
          </span>
        </span>
        <span className="text-slate-400">
          Restarts
          <span className={`ml-1.5 font-mono ${totalRestarts > 0 ? 'text-amber-400' : 'text-slate-100'}`}>
            {totalRestarts}
          </span>
        </span>
        {clusterInfo?.cpuUsageCores ? (
          <span className="text-slate-400">
            Cluster CPU
            <span className="ml-1.5 font-mono text-cyan-300">
              {formatCores(clusterInfo.cpuUsageCores)}
              {clusterInfo.cpuTotalCores ? ` / ${formatCores(clusterInfo.cpuTotalCores)}` : ''}
            </span>
          </span>
        ) : null}
        {clusterInfo?.memoryUsageBytes ? (
          <span className="text-slate-400">
            Cluster Mem
            <span className="ml-1.5 font-mono text-cyan-300">
              {formatBytes(clusterInfo.memoryUsageBytes)}
              {clusterInfo.memoryTotalBytes ? ` / ${formatBytes(clusterInfo.memoryTotalBytes)}` : ''}
            </span>
          </span>
        ) : null}
        <span className="text-slate-400">
          Storage (PVCs)
          <span className="ml-1.5 font-mono text-slate-200">
            {clusterInfo?.pvcs?.length ?? 0}
          </span>
        </span>
        {clusterInfo?.version && (
          <span className="text-slate-400 font-mono text-[11px] ml-auto">
            {clusterInfo.version} · {clusterInfo.node || 'local node'}
          </span>
        )}
      </div>

      {/* Sub-Tabs: Pods vs Persistent Volumes */}
      <Tabs
        idBase="cluster"
        label="Cluster resource views"
        activeTab={subTab}
        onChange={setSubTab}
        className="flex border-b border-slate-800 text-xs font-mono gap-1 pb-2"
        tabs={[
          {
            id: 'pods',
            label: `Workload Pods (${pods.length})`,
            icon: <Cpu className="w-3.5 h-3.5" aria-hidden="true" />,
          },
          {
            id: 'storage',
            label: `Persistent Storage (${clusterInfo?.pvcs?.length ?? 0})`,
            icon: <HardDrive className="w-3.5 h-3.5" aria-hidden="true" />,
          },
        ]}
      />

      {/* Sub-tab view: Pods vs Storage */}
      {subTab === 'pods' ? (
        <TabPanel idBase="cluster" tabId="pods" className="space-y-6">
          {/* Controls Bar: Search & Status Filter */}
          <div className="flex flex-col sm:flex-row items-center justify-between gap-4 p-4 rounded-md bg-slate-900/60 border border-slate-800">
            <div className="relative w-full sm:w-80">
              <Search className="w-4 h-4 absolute left-3 top-1/2 -translate-y-1/2 text-slate-400" aria-hidden="true" />
              <input
                id="cluster-pod-search"
                name="clusterPodSearch"
                type="text"
                placeholder="Search pod name or IP..."
                aria-label="Search pod name or IP"
                value={searchQuery}
                onChange={(e) => setSearchQuery(e.target.value)}
                className="w-full pl-9 pr-9 py-2 rounded-md bg-slate-800/80 border border-[var(--color-control-border)] text-xs text-slate-200 placeholder:text-slate-400 focus:border-cyan-500 font-mono"
              />
              {searchQuery && (
                <IconButton
                  onClick={() => setSearchQuery('')}
                  label="Clear pod search"
                  className="absolute right-1.5 top-1/2 -translate-y-1/2 text-slate-400 hover:text-slate-200"
                >
                  <X className="w-3.5 h-3.5" aria-hidden="true" />
                </IconButton>
              )}
            </div>

            <div className="flex items-center gap-3 w-full sm:w-auto justify-end text-xs font-mono">
              <label htmlFor="cluster-status-filter" className="text-slate-400">Filter:</label>
              <select
                id="cluster-status-filter"
                name="clusterStatusFilter"
                value={statusFilter}
                onChange={(e) => setStatusFilter(e.target.value)}
                className="bg-slate-800 border border-slate-700 rounded-md px-3 py-1.5 text-slate-200 focus:border-cyan-500 cursor-pointer"
              >
                <option value="all">All Pods ({pods.length})</option>
                <option value="running">Ready Only</option>
                <option value="restarted">Restarted (&gt;0)</option>
                <option value="issues">Degraded or Restarts</option>
              </select>
            </div>
          </div>

          {/* Pods Table */}
          {loading ? (
            <LoadingSpinner message="Loading cluster info…" size="lg" />
          ) : error ? (
            <EmptyState
              title="Cluster Query Failed"
              description={error}
              actionText="Retry"
              onAction={handleRetry}
            />
          ) : filteredPods.length === 0 ? (
            <EmptyState
              title="No Pods Found"
              description={
                searchQuery
                  ? `No pods matched "${searchQuery}".`
                  : 'No pods returned from cluster API.'
              }
            />
          ) : (
            <div className="rounded-md border border-slate-800 bg-slate-900/60 overflow-hidden">
              <div className="overflow-x-auto">
                <table className="w-full text-left text-xs font-mono tabular-nums">
                  <thead className="bg-slate-800/60 text-slate-400 border-b border-slate-800 text-[10px] uppercase tracking-wider">
                    <tr>
                      <th scope="col" className="p-4">Pod Name</th>
                      <th scope="col" className="p-4">Namespace</th>
                      <th scope="col" className="p-4">Status</th>
                      <th scope="col" className="p-4">CPU Usage</th>
                      <th scope="col" className="p-4">Memory</th>
                      <th scope="col" className="p-4">IP Address</th>
                      <th scope="col" className="p-4">Node</th>
                      <th scope="col" className="p-4 text-center">Restarts</th>
                      <th scope="col" className="p-4 text-right">Age</th>
                      <th scope="col" className="p-4 text-center">Actions</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-slate-800/60">
                    {filteredPods.map((p) => {
                      const hasRestarts = p.restarts > 0;
                      const hasCpu = (p.cpuUsageCores ?? 0) > 0;
                      const hasMem = (p.memoryUsageBytes ?? 0) > 0;
                      const cpuRatio = p.cpuLimitCores && p.cpuUsageCores ? p.cpuUsageCores / p.cpuLimitCores : 0;
                      const memRatio = p.memoryLimitBytes && p.memoryUsageBytes ? p.memoryUsageBytes / p.memoryLimitBytes : 0;

                      return (
                        <tr
                          key={p.name}
                          onClick={() => setSelectedPod(p)}
                          className="hover:bg-slate-800/40 cursor-pointer transition-colors group"
                        >
                          <td className="p-4 font-semibold text-slate-100">
                            <button
                              type="button"
                              onClick={(e) => {
                                e.stopPropagation();
                                setSelectedPod(p);
                              }}
                              aria-label={`Inspect pod ${p.name}`}
                              className="flex items-center gap-2 text-left max-w-full rounded-sm hover:text-cyan-300 focus-visible:text-cyan-300 transition min-h-[24px]"
                            >
                              <Cpu className="w-4 h-4 text-cyan-400 shrink-0" />
                              <span className="truncate max-w-xs">{p.name}</span>
                            </button>
                          </td>
                          <td className="p-4 text-slate-400">{p.namespace}</td>
                          <td className="p-4">
                            <div className="flex flex-col gap-1 items-start">
                              <StatusBadge
                                status={p.waitingReason || (!p.ready && p.status === 'Running' ? 'NotReady' : p.status)}
                                size="sm"
                              />
                              {p.terminatedReason && (
                                <span className="text-[10px] text-rose-400/90">
                                  last: {p.terminatedReason}
                                </span>
                              )}
                            </div>
                          </td>
                          <td className="p-4 text-slate-200">
                            {hasCpu ? (
                              <span>
                                <ThresholdValue
                                  severity={cpuRatio > cpuCrit ? 'crit' : cpuRatio > cpuWarn ? 'warn' : 'normal'}
                                  className={
                                    cpuRatio > cpuCrit
                                      ? 'text-rose-400 font-semibold'
                                      : cpuRatio > cpuWarn
                                        ? 'text-amber-400 font-semibold'
                                        : ''
                                  }
                                >
                                  {formatCores(p.cpuUsageCores)}
                                </ThresholdValue>
                                {p.cpuLimitCores ? (
                                  <span className="text-slate-400 text-[10px] ml-1">/ {formatCores(p.cpuLimitCores)}</span>
                                ) : null}
                              </span>
                            ) : (
                              <span className="text-slate-400">—</span>
                            )}
                          </td>
                          <td className="p-4 text-slate-200">
                            {hasMem ? (
                              <span>
                                <ThresholdValue
                                  severity={memRatio > memCrit ? 'crit' : memRatio > memWarn ? 'warn' : 'normal'}
                                  className={
                                    memRatio > memCrit
                                      ? 'text-rose-400 font-semibold'
                                      : memRatio > memWarn
                                        ? 'text-amber-400 font-semibold'
                                        : ''
                                  }
                                >
                                  {formatBytes(p.memoryUsageBytes)}
                                </ThresholdValue>
                                {p.memoryLimitBytes ? (
                                  <span className="text-slate-400 text-[10px] ml-1">/ {formatBytes(p.memoryLimitBytes)}</span>
                                ) : null}
                              </span>
                            ) : (
                              <span className="text-slate-400">—</span>
                            )}
                          </td>
                          <td className="p-4 text-cyan-400 font-semibold">{p.ip || '-'}</td>
                          <td className="p-4 text-slate-400">{p.node}</td>
                          <td className="p-4 text-center">
                            <span
                              className={`px-2 py-0.5 rounded text-[11px] font-semibold ${
                                hasRestarts
                                  ? 'bg-amber-500/10 text-amber-400 border border-amber-500/20'
                                  : 'text-slate-400'
                              }`}
                            >
                              {p.restarts}
                            </span>
                          </td>
                          <td
                            className="p-4 text-right text-slate-400 text-[11px]"
                            title={p.age ? new Date(p.age).toLocaleString() : undefined}
                          >
                            {formatAge(p.age)}
                          </td>
                          <td className="p-4 text-center">
                            <button
                              type="button"
                              onClick={(e) => {
                                e.stopPropagation();
                                handleOpenPodLogs(p);
                              }}
                              aria-label={`Stream logs for ${p.name}`}
                              className="btn-press inline-flex items-center gap-1 px-2.5 py-1 min-h-[24px] rounded-md bg-emerald-500/10 hover:bg-emerald-500 text-emerald-400 hover:text-slate-950 font-semibold border border-emerald-500/30 text-[11px]"
                              title="Stream Pod Logs"
                            >
                              <Terminal className="w-3.5 h-3.5" />
                              <span>Logs</span>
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
        </TabPanel>
      ) : (
        /* Storage / Persistent Volume Claims View */
        <TabPanel idBase="cluster" tabId="storage" className="rounded-md border border-slate-800 bg-slate-900/60 overflow-hidden">
          {(!clusterInfo?.pvcs || clusterInfo.pvcs.length === 0) ? (
            <div className="p-8 text-center text-xs text-slate-400 font-mono">
              <Database className="w-8 h-8 text-slate-600 mx-auto mb-2" />
              <p>No Persistent Volume Claims (PVCs) found in this namespace.</p>
            </div>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-left text-xs font-mono">
                <thead className="bg-slate-800/60 text-slate-400 border-b border-slate-800 text-[10px] uppercase tracking-wider">
                  <tr>
                    <th scope="col" className="p-4">Claim Name</th>
                    <th scope="col" className="p-4">Namespace</th>
                    <th scope="col" className="p-4">Status</th>
                    <th scope="col" className="p-4">Capacity</th>
                    <th scope="col" className="p-4">Storage Class</th>
                    <th scope="col" className="p-4">Volume</th>
                    <th scope="col" className="p-4">Access Modes</th>
                    <th scope="col" className="p-4 text-right">Age</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-800/60">
                  {clusterInfo.pvcs.map((pvc) => (
                    <tr key={pvc.name} className="hover:bg-slate-800/40 transition">
                      <td className="p-4 font-semibold text-slate-100">
                        <div className="flex items-center gap-2">
                          <Database className="w-4 h-4 text-cyan-400 shrink-0" />
                          <span>{pvc.name}</span>
                        </div>
                      </td>
                      <td className="p-4 text-slate-400">{pvc.namespace}</td>
                      <td className="p-4">
                        <span
                          className={`px-2 py-0.5 rounded text-[11px] font-semibold border ${
                            pvc.status === 'Bound'
                              ? 'bg-emerald-500/10 text-emerald-400 border-emerald-500/30'
                              : 'bg-amber-500/10 text-amber-400 border-amber-500/30'
                          }`}
                        >
                          {pvc.status}
                        </span>
                      </td>
                      <td className="p-4 text-cyan-300 font-semibold">{pvc.capacity || '—'}</td>
                      <td className="p-4 text-slate-400">{pvc.storageClass || 'default'}</td>
                      <td className="p-4 text-slate-400 truncate max-w-xs" title={pvc.volumeName}>
                        {pvc.volumeName || '—'}
                      </td>
                      <td className="p-4 text-slate-400">
                        {pvc.accessModes?.join(', ') || '—'}
                      </td>
                      <td className="p-4 text-right text-slate-400 text-[11px]">
                        {formatAge(pvc.age)}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </TabPanel>
      )}

      {/* Pod Detail Modal */}
      {selectedPod && (
        <PodDetailModal pod={selectedPod} onClose={() => setSelectedPod(null)} />
      )}
    </div>
  );
};
