import React, { Component, ErrorInfo, ReactNode, Suspense } from 'react';
import { AppProvider } from './context/AppContext';
import { useApp } from './context/useApp';
import { Header } from './components/layout/Header';
import { Navigation, MobileNav } from './components/layout/Navigation';
import { TABS } from './components/layout/tabs';
import { ToastContainer } from './components/layout/Toast';
import { LoadingSpinner } from './components/common/LoadingSpinner';
import { useDocumentTitle } from './hooks/useDocumentTitle';

const DependencyGraph = React.lazy(() =>
  import('./components/topology/DependencyGraph').then((m) => ({ default: m.DependencyGraph }))
);
const ServicesView = React.lazy(() =>
  import('./components/services/ServicesView').then((m) => ({ default: m.ServicesView }))
);
const TracesView = React.lazy(() =>
  import('./components/traces/TracesView').then((m) => ({ default: m.TracesView }))
);
const LogsView = React.lazy(() =>
  import('./components/logs/LogsView').then((m) => ({ default: m.LogsView }))
);
const EventsView = React.lazy(() =>
  import('./components/events/EventsView').then((m) => ({ default: m.EventsView }))
);
const ClusterView = React.lazy(() =>
  import('./components/cluster/ClusterView').then((m) => ({ default: m.ClusterView }))
);
const IncidentsView = React.lazy(() =>
  import('./components/incidents/IncidentsView').then((m) => ({ default: m.IncidentsView }))
);
const SettingsView = React.lazy(() =>
  import('./components/settings/SettingsView').then((m) => ({ default: m.SettingsView }))
);

const VIEWS: Record<string, React.ComponentType> = {
  topology: DependencyGraph,
  services: ServicesView,
  traces: TracesView,
  logs: LogsView,
  events: EventsView,
  cluster: ClusterView,
  incidents: IncidentsView,
  settings: SettingsView,
};

const MainContent: React.FC = () => {
  const { activeTab, activeNamespace, selectedTraceId, configReady } = useApp();
  const View = VIEWS[activeTab] ?? DependencyGraph;
  const meta = TABS.find((t) => t.id === activeTab);

  useDocumentTitle(
    meta?.label || 'KubeVision',
    activeTab === 'traces' && selectedTraceId ? selectedTraceId.slice(0, 12) : activeNamespace || undefined,
  );

  // Gate data views until the persisted config has been applied: mounting them
  // earlier fires one request without the saved namespace and a second one
  // right after — doubling the backend's most expensive calls on every load.
  if (!configReady) {
    return (
      <main id="main-content" tabIndex={-1} className="flex-1 min-h-0 overflow-y-auto flex items-center justify-center focus:outline-none">
        <LoadingSpinner size="sm" message="Loading configuration…" />
      </main>
    );
  }

  const isFlexViewport = activeTab === 'topology' || activeTab === 'logs';

  return (
    <main
      id="main-content"
      tabIndex={-1}
      className={`flex-1 min-h-0 flex flex-col focus:outline-none ${
        isFlexViewport ? 'overflow-hidden' : 'overflow-y-auto'
      }`}
    >
      {/* Every view, topology included, opens on the same title block so the
          page chrome does not shift between tabs. */}
      {meta && (
        <div className="px-6 pt-3 pb-2 shrink-0">
          <h1 className="text-[15px] font-semibold text-slate-100">{meta.label}</h1>
          <p className="text-xs text-slate-400">{meta.description}</p>
        </div>
      )}
      <Suspense
        fallback={
          <div className="p-12 flex justify-center">
            <LoadingSpinner message="Loading view…" />
          </div>
        }
      >
        {isFlexViewport ? (
          <div className="flex-1 min-h-0 flex flex-col">
            <View />
          </div>
        ) : (
          <View />
        )}
      </Suspense>
    </main>
  );
};

class AppErrorBoundary extends Component<
  { children: ReactNode },
  { hasError: boolean; message: string }
> {
  state = { hasError: false, message: '' };

  static getDerivedStateFromError(error: Error) {
    return { hasError: true, message: error?.message || 'Unexpected rendering error' };
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error('Uncaught application error:', error, info);
  }

  render() {
    if (this.state.hasError) {
      return (
        <div className="h-screen flex items-center justify-center bg-slate-950 text-slate-100 p-6">
          <div className="max-w-md w-full rounded-md border border-rose-500/40 bg-slate-900 p-6 space-y-4">
            <h1 className="text-base font-semibold text-rose-300">Something went wrong</h1>
            <p className="text-xs font-mono text-slate-300 break-words">{this.state.message}</p>
            <div className="flex gap-2">
              <button
                type="button"
                onClick={() => {
                  window.location.hash = '#/topology';
                  window.location.reload();
                }}
                className="px-3 py-1.5 rounded-md bg-cyan-500 hover:bg-cyan-400 text-slate-950 text-xs font-semibold"
              >
                Reload Dashboard
              </button>
              <button
                type="button"
                onClick={() => this.setState({ hasError: false, message: '' })}
                className="px-3 py-1.5 rounded-md bg-slate-800 hover:bg-slate-700 text-slate-200 text-xs font-medium"
              >
                Dismiss
              </button>
            </div>
          </div>
        </div>
      );
    }
    return this.props.children;
  }
}

export function App() {
  return (
    <AppErrorBoundary>
      <AppProvider>
        <a href="#main-content" className="skip-link">
          Skip to main content
        </a>
        <div className="h-screen flex bg-slate-950 text-slate-100 font-sans">
          <Navigation />
          <div className="flex-1 flex flex-col min-w-0">
            <Header />
            <MobileNav />
            <MainContent />
          </div>
          <ToastContainer />
        </div>
      </AppProvider>
    </AppErrorBoundary>
  );
}

export default App;
