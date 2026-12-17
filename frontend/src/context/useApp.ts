import { createContext, useContext } from 'react';
import type { HealthResponse, UISettings } from '../types/api';

export type TabType = 'topology' | 'services' | 'traces' | 'logs' | 'events' | 'cluster' | 'incidents' | 'settings';

export interface LogSeed {
  keyword?: string;
  pod?: string;
  fromNs?: number;
  toNs?: number;
  label?: string;
  callerPivot?: boolean;
  callerIdentifiers?: string[];
}

export interface TraceSeed {
  minDurationMs?: number;
  status?: 'error';
  targetService?: string;
}

export interface CustomTimeRange {
  startMs: number;
  endMs: number;
}

export interface OpenLogsOptions extends LogSeed {
  service?: string | null;
}

export interface OpenTracesOptions extends TraceSeed {
  service?: string | null;
}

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
  customRange: CustomTimeRange | null;
  setCustomRange: (range: CustomTimeRange | null) => void;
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
  logSeed: LogSeed | null;
  setLogSeed: (seed: LogSeed | null) => void;
  traceSeed: TraceSeed | null;
  setTraceSeed: (seed: TraceSeed | null) => void;
  navigateTab: (tab: TabType) => void;
  openLogs: (opts: OpenLogsOptions) => void;
  openTraces: (opts: OpenTracesOptions) => void;
  openServiceView: (service: string) => void;
  navResetCount: number;
  configReady: boolean;
  persistToasts: boolean;
  setPersistToasts: (persist: boolean) => void;
}

export const AppContext = createContext<AppContextType | undefined>(undefined);

export const useApp = () => {
  const context = useContext(AppContext);
  if (!context) {
    throw new Error('useApp must be used within an AppProvider');
  }
  return context;
};
