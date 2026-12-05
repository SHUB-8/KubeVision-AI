import { createContext, useContext } from 'react';
import type { HealthResponse, UISettings } from '../types/api';

export type TabType = 'topology' | 'services' | 'traces' | 'logs' | 'events' | 'cluster' | 'incidents' | 'settings';

export interface ToastMessage {
  id: string;
  type: 'success' | 'error' | 'warning' | 'info';
  message: string;
}

export interface AppContextType {
  activeTab: TabType;
  setActiveTab: (tab: TabType) => void;
  activeNamespace: string;
  setActiveNamespace: (ns: string) => void;
  timeWindow: string;
  setTimeWindow: (w: string) => void;
  refreshInterval: number;
  setRefreshInterval: (sec: number) => void;
  refreshCount: number;
  triggerRefresh: () => void;
  lastRefreshed: Date;
  health: HealthResponse | null;
  config: UISettings | null;
  updateConfigState: (newConfig: UISettings) => void;
  toasts: ToastMessage[];
  addToast: (type: ToastMessage['type'], message: string) => void;
  removeToast: (id: string) => void;
  selectedService: string | null;
  setSelectedService: (svc: string | null) => void;
  selectedTraceId: string | null;
  setSelectedTraceId: (traceId: string | null) => void;
  // One-shot seeds for cross-view navigation with preset filters (e.g. the
  // topology panel's "error logs" / "slow traces" actions). Consumers apply
  // the seed once and clear it.
  // fromNs/toNs anchor the log query to the failing span's own time: jumping
  // from a trace that happened minutes ago must not land in the live 5m window.
  logSeed: { keyword?: string; pod?: string; fromNs?: number; toNs?: number; label?: string } | null;
  setLogSeed: (
    seed: { keyword?: string; pod?: string; fromNs?: number; toNs?: number; label?: string } | null
  ) => void;
  traceSeed: { minDurationMs?: number; status?: 'error' } | null;
  setTraceSeed: (seed: { minDurationMs?: number; status?: 'error' } | null) => void;
  /** Incremented whenever the user clicks a top-level navigation tab, so active
   *  views clear local drilldown filters and return to their default list. */
  navResetCount: number;
  triggerNavReset: () => void;
  /** True once the persisted config (namespace, window) has been applied.
   *  Views gate their first fetch on this: otherwise every view fires one
   *  request without the saved namespace and a second one right after. */
  configReady: boolean;
}

export const AppContext = createContext<AppContextType | undefined>(undefined);

export const useApp = () => {
  const context = useContext(AppContext);
  if (!context) {
    throw new Error('useApp must be used within an AppProvider');
  }
  return context;
};
