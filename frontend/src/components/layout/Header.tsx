import React, { useState, useEffect, useRef } from 'react';
import { useApp } from '../../context/useApp';
import { api } from '../../services/api';
import {
  RefreshCw,
  Layers,
  Clock,
  ChevronDown,
  MoreHorizontal,
} from 'lucide-react';
import { HealthIndicator } from '../common/HealthIndicator';
import { AccessibleCombobox } from '../common/AccessibleCombobox';
import { IconButton } from '../common/IconButton';

const TIME_WINDOWS = ['1m', '5m', '15m', '30m', '1h', '6h', '24h'];
const REFRESH_INTERVALS = [
  { label: 'Off', value: 0 },
  { label: '5s', value: 5 },
  { label: '15s', value: 15 },
  { label: '30s', value: 30 },
  { label: '60s', value: 60 },
];

// Views whose queries actually accept a relative window. The others render live
// submitted/observed state (cluster, incidents, settings), where a window would
// be a lie if it looked selectable.
const TIME_SCOPED_TABS: ReadonlySet<string> = new Set([
  'topology',
  'services',
  'traces',
  'logs',
  'events',
]);

const DNS1123_LABEL = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;

/**
 * Slim status bar: telemetry store health on the left, global query
 * controls on the right. Brand and navigation live in the sidebar.
 */
export const Header: React.FC = () => {
  const {
    activeTab,
    activeNamespace,
    setActiveNamespace,
    timeWindow,
    setTimeWindow,
    refreshInterval,
    setRefreshInterval,
    refreshCount,
    triggerRefresh,
    lastRefreshed,
    health,
  } = useApp();

  const windowApplies = TIME_SCOPED_TABS.has(activeTab);

  const [isRefreshing, setIsRefreshing] = useState(false);
  const [nsInput, setNsInput] = useState('');
  const [nsError, setNsError] = useState<string | null>(null);
  const [showNsDropdown, setShowNsDropdown] = useState(false);
  const [showCompactDrawer, setShowCompactDrawer] = useState(false);
  const [clusterNamespaces, setClusterNamespaces] = useState<string[]>([]);
  const nsDropdownRef = useRef<HTMLDivElement>(null);
  const nsTriggerRef = useRef<HTMLButtonElement>(null);
  const compactMenuRef = useRef<HTMLDivElement>(null);
  const compactTriggerRef = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    const controller = new AbortController();
    api
      .getNamespaces(controller.signal)
      .then((nsList) => {
        if (!controller.signal.aborted && nsList && nsList.length > 0) {
          setClusterNamespaces(nsList);
        }
      })
      .catch(() => {});
    return () => {
      controller.abort();
    };
  }, [refreshCount, showNsDropdown]);

  useEffect(() => {
    if (!showNsDropdown) return;
    const onOutside = (event: MouseEvent | FocusEvent) => {
      if (nsDropdownRef.current && !nsDropdownRef.current.contains(event.target as Node)) {
        setShowNsDropdown(false);
        setNsError(null);
      }
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault();
        setShowNsDropdown(false);
        setNsError(null);
        nsTriggerRef.current?.focus();
      }
    };
    document.addEventListener('mousedown', onOutside);
    document.addEventListener('focusin', onOutside);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onOutside);
      document.removeEventListener('focusin', onOutside);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [showNsDropdown]);

  useEffect(() => {
    if (!showCompactDrawer) return;
    const onOutside = (event: MouseEvent | FocusEvent) => {
      if (compactMenuRef.current && !compactMenuRef.current.contains(event.target as Node)) {
        setShowCompactDrawer(false);
      }
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault();
        setShowCompactDrawer(false);
        compactTriggerRef.current?.focus();
      }
    };
    document.addEventListener('mousedown', onOutside);
    document.addEventListener('focusin', onOutside);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onOutside);
      document.removeEventListener('focusin', onOutside);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [showCompactDrawer]);

  const handleManualRefresh = () => {
    setIsRefreshing(true);
    triggerRefresh();
    setTimeout(() => setIsRefreshing(false), 600);
  };

  const namespaceOptions = Array.from(
    new Set(
      [activeNamespace, ...clusterNamespaces, ...(clusterNamespaces.length === 0 ? ['default'] : [])].filter(
        Boolean,
      ),
    ),
  );

  const commitNamespace = (raw: string) => {
    const candidate = raw.trim();
    if (!candidate) return;
    if (!DNS1123_LABEL.test(candidate)) {
      setNsError(`Invalid DNS-1123 namespace "${candidate}"`);
      return;
    }
    setNsError(null);
    setActiveNamespace(candidate);
    setNsInput('');
    setShowNsDropdown(false);
    nsTriggerRef.current?.focus();
  };

  const k8sStatus = health?.k8s ? health.k8s.split(' ')[0] : undefined;

  return (
    <header className="sticky top-0 z-40 flex h-12 shrink-0 items-center justify-between gap-2 border-b border-slate-800 bg-slate-950 px-3 sm:px-4">
      {/* Telemetry store health */}
      <div className="hidden lg:flex items-center gap-4">
        <HealthIndicator name="Prometheus" status={health?.prometheus} compact />
        <HealthIndicator name="Loki" status={health?.loki} compact />
        <HealthIndicator name="Tempo" status={health?.tempo} compact />
        <HealthIndicator name="K8s" status={k8sStatus} compact />
      </div>
      <div className="lg:hidden font-semibold text-[13px] text-slate-100 truncate">KubeVision</div>

      {/* Global query controls */}
      <div className="flex items-center gap-1.5 sm:gap-2">
        {/* Namespace picker */}
        <div className="relative" ref={nsDropdownRef}>
          <button
            ref={nsTriggerRef}
            type="button"
            onClick={() => {
              setNsError(null);
              setNsInput('');
              setShowNsDropdown((v) => !v);
            }}
            aria-label={`Namespace: ${activeNamespace || 'default'}`}
            aria-expanded={showNsDropdown}
            aria-haspopup="dialog"
            className="btn-press flex items-center gap-1.5 h-7 min-h-6 px-2 rounded-md border border-slate-800 bg-slate-900 text-xs text-slate-300 hover:border-slate-600"
          >
            <Layers className="w-3.5 h-3.5 text-slate-400 shrink-0" aria-hidden="true" />
            <span className="font-mono text-slate-100 max-w-[110px] truncate">
              {activeNamespace || 'default'}
            </span>
            <ChevronDown
              className={`w-3 h-3 text-slate-400 shrink-0 transition-transform duration-150 ${
                showNsDropdown ? 'rotate-180' : ''
              }`}
              aria-hidden="true"
            />
          </button>

          {showNsDropdown && (
            <div
              role="dialog"
              aria-label="Namespace selector"
              className="kv-popover-tr absolute right-0 mt-1.5 w-64 max-w-[calc(100vw-1.5rem)] rounded-md border border-[var(--color-control-border)] bg-slate-900 p-2.5 shadow-xl z-50"
            >
              <div className="pb-1.5 text-[10px] font-medium uppercase tracking-wider text-slate-400">
                Kubernetes Namespace
              </div>
              <AccessibleCombobox
                id="header-namespace-combobox"
                name="namespace"
                value={nsInput}
                selectedValue={activeNamespace}
                placeholder={`Current: ${activeNamespace || 'default'}`}
                ariaLabel="Choose or enter Kubernetes namespace"
                clearAriaLabel="Clear namespace input"
                toggleAriaLabel="Toggle namespaces list"
                icon={<Layers className="w-3.5 h-3.5" aria-hidden="true" />}
                options={namespaceOptions.map((ns) => ({ value: ns, label: ns }))}
                onChange={(val) => {
                  setNsInput(val);
                  if (nsError) setNsError(null);
                }}
                onSelect={commitNamespace}
                onClear={() => {
                  setNsInput('');
                  setNsError(null);
                }}
                onEscapeClose={() => {
                  setShowNsDropdown(false);
                  setNsError(null);
                  nsTriggerRef.current?.focus();
                }}
                errorMessage={nsError}
                autoFocus
                openOnMount
                className="w-full"
              />
            </div>
          )}
        </div>

        {/* Time window */}
        <div
          role="group"
          aria-label="Time window"
          aria-disabled={!windowApplies}
          title={
            windowApplies
              ? 'Relative time window for the current view'
              : 'This view shows live state — no time window'
          }
          className={`hidden sm:flex items-center gap-0.5 h-7 rounded-md border border-slate-800 bg-slate-900 px-0.5 ${
            windowApplies ? '' : 'opacity-40'
          }`}
        >
          <Clock className="w-3 h-3 text-slate-400 mx-1" aria-hidden="true" />
          {TIME_WINDOWS.map((w) => (
            <button
              key={w}
              type="button"
              onClick={() => setTimeWindow(w)}
              disabled={!windowApplies}
              aria-pressed={timeWindow === w}
              className={`min-h-6 min-w-6 inline-flex items-center justify-center px-1.5 rounded-sm font-mono text-[11px] transition-colors ${
                windowApplies ? 'cursor-pointer' : 'cursor-not-allowed'
              } ${
                timeWindow === w
                  ? 'bg-slate-800 text-slate-100 font-medium ring-1 ring-inset ring-slate-600'
                  : 'text-slate-400 hover:text-slate-200'
              }`}
            >
              {w}
            </button>
          ))}
          {!windowApplies && (
            <span className="sr-only">
              Time window unavailable: this view shows live cluster state and has no time range.
            </span>
          )}
        </div>

        {/* Refresh */}
        <div className="flex items-center gap-1 h-7 rounded-md border border-slate-800 bg-slate-900 px-1">
          <select
            id="header-refresh-interval"
            name="refreshInterval"
            value={refreshInterval}
            onChange={(e) => setRefreshInterval(Number(e.target.value))}
            aria-label="Auto-refresh interval"
            className="min-h-6 bg-transparent text-slate-200 text-[11px] font-mono px-1 cursor-pointer rounded-sm"
          >
            {REFRESH_INTERVALS.map((int) => (
              <option key={int.value} value={int.value} className="bg-slate-900">
                {int.label}
              </option>
            ))}
          </select>
          <IconButton
            label="Refresh now"
            onClick={handleManualRefresh}
            className="text-slate-400 hover:text-cyan-300"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${isRefreshing ? 'animate-spin' : ''}`} aria-hidden="true" />
          </IconButton>
        </div>

        {/* Compact overflow menu for <lg screens: exposes store health, time window & last refresh */}
        <div className="relative lg:hidden" ref={compactMenuRef}>
          <IconButton
            ref={compactTriggerRef}
            label="Telemetry health and time controls"
            expanded={showCompactDrawer}
            aria-haspopup="dialog"
            onClick={() => setShowCompactDrawer((v) => !v)}
            className="h-7 w-7 border border-slate-800 bg-slate-900 text-slate-300 hover:border-slate-600 hover:text-cyan-300"
          >
            <MoreHorizontal className="w-4 h-4" aria-hidden="true" />
          </IconButton>

          {showCompactDrawer && (
            <div
              role="dialog"
              aria-label="Telemetry health and time window controls"
              className="kv-popover-tr absolute right-0 mt-1.5 w-72 max-w-[calc(100vw-1rem)] rounded-md border border-[var(--color-control-border)] bg-slate-900 p-3 shadow-xl z-50 space-y-3"
            >
              <div>
                <div className="text-[10px] font-medium uppercase tracking-wider text-slate-400 mb-1.5">
                  Telemetry Health
                </div>
                <div className="grid grid-cols-2 gap-2">
                  <HealthIndicator name="Prometheus" status={health?.prometheus} compact />
                  <HealthIndicator name="Loki" status={health?.loki} compact />
                  <HealthIndicator name="Tempo" status={health?.tempo} compact />
                  <HealthIndicator name="K8s" status={k8sStatus} compact />
                </div>
              </div>

              <div className="sm:hidden border-t border-slate-800 pt-2.5">
                <div className="text-[10px] font-medium uppercase tracking-wider text-slate-400 mb-1.5">
                  Time Window
                </div>
                <div role="group" aria-label="Time window" className="flex flex-wrap gap-1">
                  {TIME_WINDOWS.map((w) => (
                    <button
                      key={w}
                      type="button"
                      onClick={() => {
                        setTimeWindow(w);
                        setShowCompactDrawer(false);
                        compactTriggerRef.current?.focus();
                      }}
                      disabled={!windowApplies}
                      aria-pressed={timeWindow === w}
                      className={`min-h-6 min-w-7 px-2 rounded-sm font-mono text-[11px] border ${
                        timeWindow === w
                          ? 'bg-slate-800 border-cyan-500/50 text-cyan-300 font-semibold'
                          : 'border-slate-700 text-slate-300 hover:text-white'
                      } disabled:opacity-40`}
                    >
                      {w}
                    </button>
                  ))}
                </div>
              </div>

              <div className="border-t border-slate-800 pt-2 flex items-center justify-between text-[11px] font-mono text-slate-400">
                <span>Last refreshed</span>
                <span className="tabular-nums text-slate-200">{lastRefreshed.toLocaleTimeString()}</span>
              </div>
            </div>
          )}
        </div>

        <span className="hidden lg:inline text-[11px] font-mono text-slate-400 tabular-nums">
          {lastRefreshed.toLocaleTimeString()}
        </span>
      </div>
    </header>
  );
};

export default Header;
