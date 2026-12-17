import React, { useState, useEffect, useCallback, useMemo, useRef, ReactNode } from 'react';
import { HealthResponse, UISettings } from '../types/api';
import { api } from '../services/api';
import {
  buildHashLocation,
  isValidNamespaceParam,
  isValidWindowParam,
  parseCustomRangeParams,
  parseHashLocation,
} from '../lib/urlState';
import {
  AppContext,
  AppContextType,
  CustomTimeRange,
  LogSeed,
  OpenLogsOptions,
  OpenTracesOptions,
  TabType,
  ToastMessage,
  TraceSeed,
} from './useApp';

const GLOBAL_PARAM_KEYS = new Set(['ns', 'win', 'from', 'to']);

function getInitialHashState() {
  if (typeof window === 'undefined') {
    return {
      tab: 'topology' as TabType,
      traceId: null as string | null,
      ns: null as string | null,
      win: null as string | null,
      customRange: null as CustomTimeRange | null,
    };
  }
  const parsed = parseHashLocation(window.location.hash || '#/topology');
  const rawNs = parsed.params.get('ns');
  const rawWin = parsed.params.get('win');
  return {
    tab: parsed.tab,
    traceId: parsed.traceId,
    ns: isValidNamespaceParam(rawNs) ? rawNs : null,
    win: isValidWindowParam(rawWin) ? rawWin : null,
    customRange: parseCustomRangeParams(parsed.params),
  };
}

export const AppProvider: React.FC<{ children: ReactNode }> = ({ children }) => {
  const initialHashRef = useRef(getInitialHashState());
  const hasUrlNsRef = useRef(initialHashRef.current.ns !== null);
  const hasUrlWinRef = useRef(
    initialHashRef.current.win !== null || initialHashRef.current.customRange !== null,
  );
  const lastRouteKeyRef = useRef(
    `${initialHashRef.current.tab}:${initialHashRef.current.traceId ?? ''}`,
  );

  const [activeTab, setActiveTab] = useState<TabType>(() => initialHashRef.current.tab);
  const [activeNamespace, setActiveNamespace] = useState<string>(
    () => initialHashRef.current.ns ?? '',
  );
  const [timeWindow, setTimeWindowState] = useState<string>(
    () => initialHashRef.current.win ?? '5m',
  );
  const [customRange, setCustomRangeState] = useState<CustomTimeRange | null>(
    () => initialHashRef.current.customRange,
  );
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
  const [selectedTraceId, setSelectedTraceId] = useState<string | null>(
    () => initialHashRef.current.traceId,
  );
  const [logSeed, setLogSeed] = useState<LogSeed | null>(null);
  const [traceSeed, setTraceSeed] = useState<TraceSeed | null>(null);
  const [navResetCount, setNavResetCount] = useState<number>(0);
  const [configReady, setConfigReady] = useState(false);

  const setTimeWindow = useCallback((w: string) => {
    setCustomRangeState(null);
    setTimeWindowState(w);
  }, []);

  const setCustomRange = useCallback((range: CustomTimeRange | null) => {
    setCustomRangeState(range);
  }, []);

  const stripNonGlobalHashParams = useCallback(() => {
    if (typeof window === 'undefined') return;
    const parsed = parseHashLocation(window.location.hash || '#/topology');
    const cleanParams = new URLSearchParams();
    for (const key of GLOBAL_PARAM_KEYS) {
      const val = parsed.params.get(key);
      if (val) cleanParams.set(key, val);
    }
    const cleanHash = buildHashLocation({
      tab: parsed.tab,
      traceId: parsed.traceId,
      params: cleanParams,
    });
    if (window.location.hash !== cleanHash) {
      window.history.replaceState(null, '', cleanHash);
    }
  }, []);

  const navigateTab = useCallback((tab: TabType) => {
    stripNonGlobalHashParams();
    setSelectedService(null);
    setSelectedTraceId(null);
    setLogSeed(null);
    setTraceSeed(null);
    setNavResetCount((c) => c + 1);
    setActiveTab(tab);
  }, [stripNonGlobalHashParams]);

  const openLogs = useCallback(({
    service,
    pod,
    keyword,
    fromNs,
    toNs,
    label,
    callerPivot,
    callerIdentifiers,
  }: OpenLogsOptions) => {
    stripNonGlobalHashParams();
    setSelectedService(service ?? null);
    const hasSeed =
      pod !== undefined ||
      keyword !== undefined ||
      fromNs !== undefined ||
      toNs !== undefined ||
      label !== undefined ||
      callerPivot !== undefined ||
      callerIdentifiers !== undefined;
    setLogSeed(
      hasSeed
        ? { pod, keyword, fromNs, toNs, label, callerPivot, callerIdentifiers }
        : null,
    );
    setActiveTab('logs');
  }, [stripNonGlobalHashParams]);

  const openTraces = useCallback(({ service, targetService, status, minDurationMs }: OpenTracesOptions) => {
    stripNonGlobalHashParams();
    setSelectedTraceId(null);
    setSelectedService(service ?? null);
    const hasSeed =
      status !== undefined || minDurationMs !== undefined || targetService !== undefined;
    setTraceSeed(hasSeed ? { status, minDurationMs, targetService } : null);
    setActiveTab('traces');
  }, [stripNonGlobalHashParams]);

  const openServiceView = useCallback((service: string) => {
    stripNonGlobalHashParams();
    setSelectedService(service);
    setActiveTab('services');
  }, [stripNonGlobalHashParams]);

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
        if (cfg.namespace && !hasUrlNsRef.current) setActiveNamespace(cfg.namespace);
        if (cfg.timeWindow && !hasUrlWinRef.current) setTimeWindowState(cfg.timeWindow);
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
    if (refreshInterval <= 0 || customRange !== null) return;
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
  }, [refreshInterval, customRange, triggerRefresh, fetchHealth]);

  useEffect(() => {
    if (!configReady || typeof window === 'undefined') return;
    const parsed = parseHashLocation(window.location.hash || '#/topology');
    const nextParams = new URLSearchParams(parsed.params);

    const defaultNs = config?.namespace || 'default';
    if (activeNamespace && activeNamespace !== defaultNs) {
      nextParams.set('ns', activeNamespace);
    } else {
      nextParams.delete('ns');
    }

    if (customRange) {
      nextParams.delete('win');
      nextParams.set('from', Math.floor(customRange.startMs / 1000).toString());
      nextParams.set('to', Math.ceil(customRange.endMs / 1000).toString());
    } else {
      nextParams.delete('from');
      nextParams.delete('to');
      if (timeWindow && timeWindow !== '5m') {
        nextParams.set('win', timeWindow);
      } else {
        nextParams.delete('win');
      }
    }

    const traceId = selectedTraceId && activeTab === 'traces' ? selectedTraceId : null;
    const nextHash = buildHashLocation({ tab: activeTab, traceId, params: nextParams });
    const routeKey = `${activeTab}:${traceId ?? ''}`;
    const routeChanged = lastRouteKeyRef.current !== routeKey;
    lastRouteKeyRef.current = routeKey;

    if (window.location.hash !== nextHash) {
      if (routeChanged) {
        window.history.pushState(null, '', nextHash);
      } else {
        window.history.replaceState(null, '', nextHash);
      }
    }
  }, [activeTab, selectedTraceId, activeNamespace, timeWindow, customRange, config?.namespace, configReady]);

  useEffect(() => {
    const onPop = () => {
      const parsed = parseHashLocation(window.location.hash || '#/topology');
      setActiveTab(parsed.tab);
      setSelectedTraceId(parsed.traceId);
      const rawNs = parsed.params.get('ns');
      if (isValidNamespaceParam(rawNs)) setActiveNamespace(rawNs);
      const nextCustom = parseCustomRangeParams(parsed.params);
      setCustomRangeState(nextCustom);
      const rawWin = parsed.params.get('win');
      if (!nextCustom && isValidWindowParam(rawWin)) {
        setTimeWindowState(rawWin);
      } else if (!nextCustom && !rawWin && config?.timeWindow) {
        setTimeWindowState(config.timeWindow);
      }
    };
    window.addEventListener('popstate', onPop);
    window.addEventListener('hashchange', onPop);
    return () => {
      window.removeEventListener('popstate', onPop);
      window.removeEventListener('hashchange', onPop);
    };
  }, [config?.timeWindow]);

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
      customRange,
      setCustomRange,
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
      configReady,
      persistToasts,
      setPersistToasts,
    }),
    [
      activeTab,
      activeNamespace,
      timeWindow,
      setTimeWindow,
      customRange,
      setCustomRange,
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
      configReady,
      persistToasts,
      setPersistToasts,
    ]
  );

  return <AppContext value={contextValue}>{children}</AppContext>;
};
