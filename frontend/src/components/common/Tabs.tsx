import React, { useRef } from 'react';

export interface TabOption<T extends string> {
  id: T;
  label: React.ReactNode;
  icon?: React.ReactNode;
}

interface TabsProps<T extends string> {
  idBase: string;
  label: string;
  tabs: TabOption<T>[];
  activeTab: T;
  onChange: (id: T) => void;
  className?: string;
}

/**
 * WAI-ARIA Tabs component implementing `role="tablist"`, `role="tab"`, roving
 * `tabIndex`, and Left/Right/Home/End keyboard navigation.
 */
export function Tabs<T extends string>({
  idBase,
  label,
  tabs,
  activeTab,
  onChange,
  className = '',
}: TabsProps<T>) {
  const tabRefs = useRef<Array<HTMLButtonElement | null>>([]);

  const handleKeyDown = (index: number, e: React.KeyboardEvent<HTMLButtonElement>) => {
    let nextIndex = -1;
    if (e.key === 'ArrowRight') nextIndex = (index + 1) % tabs.length;
    else if (e.key === 'ArrowLeft') nextIndex = (index - 1 + tabs.length) % tabs.length;
    else if (e.key === 'Home') nextIndex = 0;
    else if (e.key === 'End') nextIndex = tabs.length - 1;
    if (nextIndex === -1) return;

    e.preventDefault();
    const targetTab = tabs[nextIndex];
    onChange(targetTab.id);
    tabRefs.current[nextIndex]?.focus();
  };

  return (
    <div role="tablist" aria-label={label} className={className}>
      {tabs.map((tab, idx) => {
        const selected = tab.id === activeTab;
        return (
          <button
            key={tab.id}
            ref={(el) => {
              tabRefs.current[idx] = el;
            }}
            id={`${idBase}-tab-${tab.id}`}
            type="button"
            role="tab"
            aria-selected={selected}
            aria-controls={`${idBase}-panel-${tab.id}`}
            tabIndex={selected ? 0 : -1}
            onClick={() => onChange(tab.id)}
            onKeyDown={(e) => handleKeyDown(idx, e)}
            className={`btn-press min-h-6 flex items-center gap-2 px-4 py-2 rounded-md border transition ${
              selected
                ? 'bg-slate-800 text-cyan-400 font-semibold border-[var(--color-control-border)]'
                : 'border-transparent text-slate-400 hover:text-slate-200'
            }`}
          >
            {tab.icon}
            <span>{tab.label}</span>
          </button>
        );
      })}
    </div>
  );
}

interface TabPanelProps<T extends string> {
  idBase: string;
  tabId: T;
  className?: string;
  children: React.ReactNode;
}

export function TabPanel<T extends string>({
  idBase,
  tabId,
  className = '',
  children,
}: TabPanelProps<T>) {
  return (
    <div
      id={`${idBase}-panel-${tabId}`}
      role="tabpanel"
      aria-labelledby={`${idBase}-tab-${tabId}`}
      className={className}
    >
      {children}
    </div>
  );
}
