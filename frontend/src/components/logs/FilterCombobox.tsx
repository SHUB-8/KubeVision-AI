import React, { useEffect, useMemo, useRef, useState } from 'react';
import { ChevronDown, X } from 'lucide-react';

export interface ComboboxOption {
  value: string;
  label: string;
  hint?: string;
  group?: string;
}

interface FilterComboboxProps {
  id: string;
  name: string;
  value: string;
  placeholder: string;
  ariaLabel: string;
  clearAriaLabel: string;
  toggleAriaLabel: string;
  icon: React.ReactNode;
  options: ComboboxOption[];
  emptyOptionLabel?: string;
  onChange: (value: string) => void;
  onSelect: (value: string) => void;
  onClear: () => void;
  className?: string;
}

/**
 * Searchable filter input paired with a grouped dropdown menu.
 * Opening via click/chevron keeps the full list visible so switching away from
 * an active selection works without clearing first; typing narrows the list.
 */
export const FilterCombobox: React.FC<FilterComboboxProps> = ({
  id,
  name,
  value,
  placeholder,
  ariaLabel,
  clearAriaLabel,
  toggleAriaLabel,
  icon,
  options,
  emptyOptionLabel,
  onChange,
  onSelect,
  onClear,
  className = 'w-full sm:w-64',
}) => {
  const [open, setOpen] = useState(false);
  const [hasTyped, setHasTyped] = useState(false);
  const containerRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    if (!open) return;
    const onOutsideEvent = (event: Event) => {
      if (containerRef.current && !containerRef.current.contains(event.target as Node)) {
        setOpen(false);
        setHasTyped(false);
      }
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setOpen(false);
        setHasTyped(false);
      }
    };
    document.addEventListener('mousedown', onOutsideEvent);
    document.addEventListener('focusin', onOutsideEvent);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onOutsideEvent);
      document.removeEventListener('focusin', onOutsideEvent);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [open]);

  const filteredOptions = useMemo(() => {
    const q = value.trim().toLowerCase();
    if (!hasTyped || !q) return options;
    return options.filter(
      (opt) =>
        opt.label.toLowerCase().includes(q) ||
        opt.value.toLowerCase().includes(q) ||
        (opt.hint && opt.hint.toLowerCase().includes(q)) ||
        (opt.group && opt.group.toLowerCase().includes(q))
    );
  }, [options, value, hasTyped]);

  const groupedOptions = useMemo(() => {
    const groups = new Map<string, ComboboxOption[]>();
    for (const opt of filteredOptions) {
      const key = opt.group ?? '';
      const list = groups.get(key) ?? [];
      list.push(opt);
      groups.set(key, list);
    }
    return Array.from(groups.entries());
  }, [filteredOptions]);

  const showEmptyRow = Boolean(emptyOptionLabel && (!hasTyped || !value.trim()));
  const hasMenuItems = showEmptyRow || groupedOptions.length > 0;

  return (
    <div ref={containerRef} className={`relative ${className}`}>
      <span className="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-slate-400">
        {icon}
      </span>
      <input
        ref={inputRef}
        id={id}
        name={name}
        type="text"
        role="combobox"
        aria-expanded={open}
        aria-controls={`${id}-listbox`}
        aria-autocomplete="list"
        aria-label={ariaLabel}
        placeholder={placeholder}
        value={value}
        onFocus={() => {
          setOpen(true);
          setHasTyped(false);
        }}
        onChange={(e) => {
          setHasTyped(true);
          setOpen(true);
          onChange(e.target.value);
        }}
        onKeyDown={(e) => {
          if (e.key === 'Enter') {
            setOpen(false);
            setHasTyped(false);
            onSelect(value);
          }
        }}
        className={`w-full pl-9 ${
          value ? 'pr-12' : 'pr-8'
        } py-1.5 rounded-md bg-slate-800/80 border border-slate-700/80 text-xs text-slate-200 placeholder:text-slate-400 focus:border-cyan-500 font-mono`}
      />
      {value && (
        <button
          type="button"
          onClick={() => {
            setHasTyped(false);
            setOpen(false);
            onClear();
          }}
          aria-label={clearAriaLabel}
          className="btn-press absolute right-7 top-1/2 -translate-y-1/2 text-slate-400 hover:text-slate-200 p-0.5 rounded-sm"
        >
          <X className="w-3 h-3" />
        </button>
      )}
      <button
        type="button"
        onClick={() => {
          setOpen((prev) => {
            const next = !prev;
            if (next) {
              setHasTyped(false);
              inputRef.current?.focus();
            }
            return next;
          });
        }}
        aria-label={toggleAriaLabel}
        className="btn-press absolute right-1.5 top-1/2 -translate-y-1/2 text-slate-400 hover:text-slate-200 p-0.5 rounded-sm"
      >
        <ChevronDown className={`w-3.5 h-3.5 transition-transform duration-150 ${open ? 'rotate-180' : ''}`} />
      </button>

      {open && (
        <div
          id={`${id}-listbox`}
          role="listbox"
          className="kv-popover-tl absolute left-0 top-full mt-1 z-30 min-w-full w-max max-w-[360px] max-h-72 overflow-y-auto rounded-md border border-slate-700 bg-slate-900 py-1 shadow-xl font-mono text-xs"
        >
          {showEmptyRow && emptyOptionLabel && (
            <button
              type="button"
              role="option"
              aria-selected={value === ''}
              onClick={() => {
                setHasTyped(false);
                setOpen(false);
                onClear();
              }}
              className={`w-full px-2.5 py-1.5 text-left flex items-center justify-between gap-3 transition-colors ${
                value === ''
                  ? 'bg-cyan-500/15 text-cyan-300'
                  : 'text-slate-200 hover:bg-slate-800'
              }`}
            >
              <span>{emptyOptionLabel}</span>
            </button>
          )}

          {hasMenuItems ? (
            groupedOptions.map(([group, items]) => (
              <div key={group || '__ungrouped'}>
                {group && (
                  <div className="px-2.5 pt-2 pb-1 text-[10px] uppercase tracking-wider text-slate-400 border-t border-slate-800/80 first:border-t-0">
                    {group}
                  </div>
                )}
                {items.map((opt) => {
                  const selected = value === opt.value;
                  return (
                    <button
                      key={`${group}:${opt.value}`}
                      type="button"
                      role="option"
                      aria-selected={selected}
                      onClick={() => {
                        setHasTyped(false);
                        setOpen(false);
                        onSelect(opt.value);
                      }}
                      className={`w-full px-2.5 py-1.5 text-left flex items-center justify-between gap-3 transition-colors ${
                        selected
                          ? 'bg-cyan-500/15 text-cyan-300'
                          : 'text-slate-200 hover:bg-slate-800'
                      }`}
                    >
                      <span className="truncate">{opt.label}</span>
                      {opt.hint && (
                        <span className="text-[10px] text-slate-400 shrink-0 truncate max-w-[160px]">
                          {opt.hint}
                        </span>
                      )}
                    </button>
                  );
                })}
              </div>
            ))
          ) : (
            <div className="px-2.5 py-2 text-[11px] text-slate-400">
              Press Enter to filter by “{value.trim()}”
            </div>
          )}
        </div>
      )}
    </div>
  );
};
