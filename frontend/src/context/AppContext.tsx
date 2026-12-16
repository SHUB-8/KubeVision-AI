import React, { useState, useEffect, useCallback, useMemo, ReactNode } from 'react';
import { HealthResponse, UISettings } from '../types/api';
import { api } from '../services/api';
import {
  AppContext,
  AppContextType,
  LogSeed,
  OpenLogsOptions,
  OpenTracesOptions,
  TabType,
  ToastMessage,
  TraceSeed,
} from './useApp';

const TAB_IDS: TabType[] = [
  'topology', 'services', 'traces', 'logs', 'events', 'cluster', 'incidents', 'settings',
];

/** `#/logs`, `#/traces`, `#/trace/<id>` — shareable and refresh-safe. */
function parseHash(): { tab: TabType | null; traceId: string | null } {
  const h = window.location.hash.replace(/^#\/?/, '');
  if (!h) return { tab: null, traceId: null };
  const parts = h.split('/');
  if (parts[0] === 'trace' && parts[1]) {
    try {
      return { tab: 'traces', traceId: decodeURIComponent(parts[1]) };
    } catch {
      return { tab: 'traces', traceId: null };
    }
  }
  if ((TAB_IDS as string[]).includes(parts[0])) {
    return { tab: parts[0] as TabType, traceId: null };
  }
  return { tab: null, traceId: null };
}

export const AppProvider: React.FC<{ children: ReactNode }> = ({ children }) => {
  const [activeTab, setActiveTab] = useState<TabType>(() => parseHash().tab ?? 'topology');
  const [activeNamespace, setActiveNamespace] = useState<string>('');
  const [timeWindow, setTimeWindow] = useState<string>('5m');
  const [refreshInterval, setRefreshInterval] = useState<number>(15);
  const [refreshCount, setRefreshCount] = useState<number>(0);
  const [lastRefreshed, setLastRefreshed] = useState<Date>(() => new Date());
  const [health, setHealth] = useState<HealthResponse | null>(null);
  const [config, setConfig] = useState<UISettings | null>(null);
  const [toasts, setToasts] = useState<ToastMessage[]>([]);
  const [persistToasts, setPersistToastsState] = useState<boolean>(() => {
    try {
      return localStorage.getItem('kubevision_toast_persist') === 'true';
    } catch {
      return false;
    }
  });
  const setPersistToasts = useCallback((persist: boolean) => {
    setPersistToastsState(persist);
    try {
      localStorage.setItem('kubevision_toast_persist', String(persist));
    } catch {
      // ignore storage failures
    }
  }, []);
  const [selectedService, setSelectedService] = useState<string | null>(null);
  const [selectedTraceId, setSelectedTraceId] = useState<string | null>(() => parseHash().traceId);
  const [logSeed, setLogSeed] = useState<LogSeed | null>(null);
  const [traceSeed, setTraceSeed] = useState<TraceSeed | null>(null);
  const [navResetCount, setNavResetCount] = useState<number>(0);
  const [configReady, setConfigReady] = useState(false);

  const triggerNavReset = useCallback(() => {
    setNavResetCount((c) => c + 1);
  }, []);

  const navigateTab = useCallback((tab: TabType) => {
    setSelectedService(null);
    setSelectedTraceId(null);
    setLogSeed(null);
    setTraceSeed(null);
    setNavResetCount((c) => c + 1);
    setActiveTab(tab);
  }, []);

  const openLogs = useCallback(({ service, pod, keyword, fromNs, toNs, label }: OpenLogsOptions) => {
    setSelectedService(service ?? null);
    const hasSeed =
      pod !== undefined ||
      keyword !== undefined ||
      fromNs !== undefined ||
      toNs !== undefined ||
      label !== undefined;
    setLogSeed(hasSeed ? { pod, keyword, fromNs, toNs, label } : null);
    setActiveTab('logs');
  }, []);

  const openTraces = useCallback(({ service, status, minDurationMs }: OpenTracesOptions) => {
    setSelectedTraceId(null);
    setSelectedService(service ?? null);
    const hasSeed = status !== undefined || minDurationMs !== undefined;
    setTraceSeed(hasSeed ? { status, minDurationMs } : null);
    setActiveTab('traces');
  }, []);

  const openServiceView = useCallback((service: string) => {
    setSelectedService(service);
    setActiveTab('services');
  }, []);

  const addToast = useCallback((type: ToastMessage['type'], message: string) => {
    const id = Math.random().toString(36).substring(2, 9);
    setToasts((prev) => [...prev, { id, type, message }]);
  }, []);

  const removeToast = useCallback((id: string) => {
    setToasts((prev) => prev.filter((t) => t.id !== id));
  }, []);

  const triggerRefresh = useCallback(() => {
    setRefreshCount((c) => c + 1);
    setLastRefreshed(new Date());
  }, []);

  const fetchHealth = useCallback(async () => {
    try {
      const data = await api.getHealth();
      setHealth(data);
    } catch (err: any) {
      console.warn('Failed to fetch health status:', err.message);
    }
  }, []);

  useEffect(() => {
    let active = true;
    api.getHealth()
      .then((data) => {
        if (active) setHealth(data);
      })
      .catch((err: any) => {
        console.warn('Failed to fetch health status:', err.message);
      });
    api.getConfig()
      .then((cfg) => {
        if (!active) return;
        setConfig(cfg);
        if (cfg.namespace) setActiveNamespace(cfg.namespace);
        if (cfg.timeWindow) setTimeWindow(cfg.timeWindow);
        if (cfg.refreshInterval !== undefined) setRefreshInterval(cfg.refreshInterval);
      })
      .catch((err: any) => {
        console.warn('Failed to fetch config:', err.message);
      })
      .finally(() => {
        if (active) setConfigReady(true);
      });
    return () => {
      active = false;
    };
  }, []);

  useEffect(() => {
    if (refreshInterval <= 0) return;
    let lastTick = Date.now();
    const tick = () => {
      if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return;
      lastTick = Date.now();
      triggerRefresh();
      fetchHealth();
    };
    const interval = setInterval(tick, refreshInterval * 1000);
    const onVisibilityChange = () => {
      if (document.visibilityState === 'visible' && Date.now() - lastTick >= refreshInterval * 1000) {
        tick();
      }
    };
    document.addEventListener('visibilitychange', onVisibilityChange);
    return () => {
      clearInterval(interval);
      document.removeEventListener('visibilitychange', onVisibilityChange);
    };
  }, [refreshInterval, triggerRefresh, fetchHealth]);

  useEffect(() => {
    const hash =
      selectedTraceId && activeTab === 'traces'
        ? `#/trace/${selectedTraceId}`
        : `#/${activeTab}`;
    if (window.location.hash !== hash) {
      window.history.pushState(null, '', hash);
    }
  }, [activeTab, selectedTraceId]);

  useEffect(() => {
    const onPop = () => {
      const { tab, traceId } = parseHash();
      if (tab) setActiveTab(tab);
      setSelectedTraceId(traceId);
    };
    window.addEventListener('popstate', onPop);
    window.addEventListener('hashchange', onPop);
    return () => {
      window.removeEventListener('popstate', onPop);
      window.removeEventListener('hashchange', onPop);
    };
  }, []);

  const updateConfigState = useCallback((newConfig: UISettings) => {
    setConfig(newConfig);
    if (newConfig.namespace) setActiveNamespace(newConfig.namespace);
    if (newConfig.timeWindow) setTimeWindow(newConfig.timeWindow);
    if (newConfig.refreshInterval !== undefined) setRefreshInterval(newConfig.refreshInterval);
  }, []);

  const contextValue = useMemo<AppContextType>(
    () => ({
      activeTab,
      setActiveTab,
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
      config,
      updateConfigState,
      toasts,
      addToast,
      removeToast,
      selectedService,
      setSelectedService,
      selectedTraceId,
      setSelectedTraceId,
      logSeed,
      setLogSeed,
      traceSeed,
      setTraceSeed,
      navigateTab,
      openLogs,
      openTraces,
      openServiceView,
      navResetCount,
      triggerNavReset,
      configReady,
      persistToasts,
      setPersistToasts,
    }),
    [
      activeTab,
      activeNamespace,
      timeWindow,
      refreshInterval,
      refreshCount,
      triggerRefresh,
      lastRefreshed,
      health,
      config,
      updateConfigState,
      toasts,
      addToast,
      removeToast,
      selectedService,
      selectedTraceId,
      logSeed,
      traceSeed,
      navigateTab,
      openLogs,
      openTraces,
      openServiceView,
      navResetCount,
      triggerNavReset,
      configReady,
      persistToasts,
      setPersistToasts,
    ]
  );

  return <AppContext.Provider value={contextValue}>{children}</AppContext.Provider>;
};
