import React, { useEffect, useMemo, useRef, useState } from 'react';
import { ChevronDown, X } from 'lucide-react';
import { IconButton } from './IconButton';

export interface ComboboxOption {
  value: string;
  label: string;
  hint?: string;
  group?: string;
}

export interface AccessibleComboboxProps {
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
  onEscapeClose?: () => void;
  errorMessage?: string | null;
  selectedValue?: string;
  autoFocus?: boolean;
  openOnMount?: boolean;
  className?: string;
}

interface FlatOption {
  index: number;
  optionId: string;
  kind: 'empty' | 'option';
  value: string;
}

/**
 * WAI-ARIA 1.2 searchable combobox with `aria-activedescendant`, Arrow/Home/End
 * keyboard navigation, grouped listbox semantics, non-tabbable options, and
 * 24x24px minimum action targets.
 */
export const AccessibleCombobox: React.FC<AccessibleComboboxProps> = ({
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
  onEscapeClose,
  errorMessage,
  selectedValue,
  autoFocus = false,
  openOnMount = false,
  className = 'w-60',
}) => {
  const [open, setOpen] = useState(openOnMount);
  const [hasTyped, setHasTyped] = useState(false);
  const [activeIndex, setActiveIndex] = useState(-1);
  const containerRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const optionRefs = useRef<Map<number, HTMLDivElement>>(new Map());

  const currentSelected = selectedValue !== undefined ? selectedValue : value;

  useEffect(() => {
    if (autoFocus) {
      inputRef.current?.focus();
    }
  }, [autoFocus]);

  useEffect(() => {
    if (!open) return;
    const onOutsideEvent = (event: MouseEvent | FocusEvent) => {
      if (containerRef.current && !containerRef.current.contains(event.target as Node)) {
        setOpen(false);
        setHasTyped(false);
        setActiveIndex(-1);
      }
    };
    const onDocKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setOpen(false);
        setHasTyped(false);
        setActiveIndex(-1);
      }
    };
    document.addEventListener('mousedown', onOutsideEvent);
    document.addEventListener('focusin', onOutsideEvent);
    document.addEventListener('keydown', onDocKeyDown);
    return () => {
      document.removeEventListener('mousedown', onOutsideEvent);
      document.removeEventListener('focusin', onOutsideEvent);
      document.removeEventListener('keydown', onDocKeyDown);
    };
  }, [open]);

  const filteredOptions = useMemo(() => {
    const q = value.trim().toLowerCase();
    if (!q || !hasTyped) return options;
    return options.filter(
      (opt) =>
        opt.label.toLowerCase().includes(q) ||
        opt.value.toLowerCase().includes(q) ||
        (opt.hint?.toLowerCase().includes(q) ?? false),
    );
  }, [options, value, hasTyped]);

  const groupedOptions = useMemo(() => {
    const groups = new Map<string, ComboboxOption[]>();
    for (const opt of filteredOptions) {
      const key = opt.group ?? '';
      const existing = groups.get(key);
      if (existing) existing.push(opt);
      else groups.set(key, [opt]);
    }
    return Array.from(groups.entries());
  }, [filteredOptions]);

  const showEmptyRow = Boolean(emptyOptionLabel) && (!hasTyped || value.trim() === '');

  const flatItems = useMemo<FlatOption[]>(() => {
    const list: FlatOption[] = [];
    if (showEmptyRow && emptyOptionLabel) {
      list.push({
        index: list.length,
        optionId: `${id}-option-${list.length}`,
        kind: 'empty',
        value: '',
      });
    }
    for (const [, items] of groupedOptions) {
      for (const opt of items) {
        list.push({
          index: list.length,
          optionId: `${id}-option-${list.length}`,
          kind: 'option',
          value: opt.value,
        });
      }
    }
    return list;
  }, [showEmptyRow, emptyOptionLabel, groupedOptions, id]);

  const safeActiveIndex =
    activeIndex >= 0 && activeIndex < flatItems.length ? activeIndex : -1;
  const activeOption = safeActiveIndex >= 0 ? flatItems[safeActiveIndex] : undefined;

  useEffect(() => {
    if (!open || safeActiveIndex < 0) return;
    optionRefs.current.get(safeActiveIndex)?.scrollIntoView({ block: 'nearest' });
  }, [open, safeActiveIndex]);

  const commitOption = (item: FlatOption) => {
    setHasTyped(false);
    setOpen(false);
    setActiveIndex(-1);
    if (item.kind === 'empty') {
      onClear();
    } else {
      onSelect(item.value);
    }
  };

  const handleInputKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      if (!open) {
        setOpen(true);
        setActiveIndex(flatItems.length > 0 ? 0 : -1);
      } else if (flatItems.length > 0) {
        setActiveIndex((prev) => (prev < 0 || prev >= flatItems.length - 1 ? 0 : prev + 1));
      }
      return;
    }
    if (e.key === 'ArrowUp') {
      e.preventDefault();
      if (!open) {
        setOpen(true);
        setActiveIndex(flatItems.length > 0 ? flatItems.length - 1 : -1);
      } else if (flatItems.length > 0) {
        setActiveIndex((prev) => (prev <= 0 ? flatItems.length - 1 : prev - 1));
      }
      return;
    }
    if (e.key === 'Home' && open && flatItems.length > 0) {
      e.preventDefault();
      setActiveIndex(0);
      return;
    }
    if (e.key === 'End' && open && flatItems.length > 0) {
      e.preventDefault();
      setActiveIndex(flatItems.length - 1);
      return;
    }
    if (e.key === 'Enter') {
      e.preventDefault();
      if (open && activeOption) {
        commitOption(activeOption);
      } else {
        setOpen(false);
        setHasTyped(false);
        setActiveIndex(-1);
        onSelect(value);
      }
      return;
    }
    if (e.key === 'Escape') {
      if (open) {
        e.preventDefault();
        e.stopPropagation();
        setOpen(false);
        setHasTyped(false);
        setActiveIndex(-1);
        onEscapeClose?.();
      } else if (onEscapeClose) {
        e.preventDefault();
        e.stopPropagation();
        onEscapeClose();
      }
    }
  };

  const listboxId = `${id}-listbox`;
  const errorId = `${id}-error`;
  const hasMenuItems = groupedOptions.length > 0 || showEmptyRow;

  // Compute starting option index per rendered group so option IDs match flatItems 1:1.
  let runningIdx = showEmptyRow && emptyOptionLabel ? 1 : 0;

  return (
    <div ref={containerRef} className={`relative ${className}`}>
      <span className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-slate-400">
        {icon}
      </span>
      <input
        ref={inputRef}
        id={id}
        name={name}
        type="text"
        role="combobox"
        aria-expanded={open}
        aria-controls={open ? listboxId : undefined}
        aria-autocomplete="list"
        aria-activedescendant={open && activeOption ? activeOption.optionId : undefined}
        aria-label={ariaLabel}
        aria-invalid={errorMessage ? true : undefined}
        aria-describedby={errorMessage ? errorId : undefined}
        placeholder={placeholder}
        value={value}
        onFocus={() => {
          setOpen(true);
          setHasTyped(false);
        }}
        onChange={(e) => {
          setHasTyped(true);
          setOpen(true);
          setActiveIndex(-1);
          onChange(e.target.value);
        }}
        onKeyDown={handleInputKeyDown}
        className={`w-full pl-8 ${
          value ? 'pr-14' : 'pr-8'
        } py-1.5 min-h-[30px] rounded-md bg-slate-900 border text-xs text-slate-200 placeholder:text-[var(--color-text-muted)] focus:border-cyan-500 font-mono ${
          errorMessage ? 'border-rose-500/70' : 'border-[var(--color-control-border)]'
        }`}
      />
      <div className="absolute right-1 top-1/2 -translate-y-1/2 flex items-center gap-0.5">
        {value && (
          <IconButton
            label={clearAriaLabel}
            onClick={() => {
              setHasTyped(false);
              setOpen(false);
              setActiveIndex(-1);
              onClear();
              inputRef.current?.focus();
            }}
            className="text-slate-400 hover:text-slate-200"
          >
            <X className="w-3 h-3" aria-hidden="true" />
          </IconButton>
        )}
        <IconButton
          label={toggleAriaLabel}
          expanded={open}
          onClick={() => {
            setHasTyped(false);
            setActiveIndex(-1);
            setOpen((prev) => {
              const next = !prev;
              if (next) inputRef.current?.focus();
              return next;
            });
          }}
          className="text-slate-400 hover:text-slate-200"
        >
          <ChevronDown
            className={`w-3.5 h-3.5 transition-transform duration-150 ${open ? 'rotate-180' : ''}`}
            aria-hidden="true"
          />
        </IconButton>
      </div>

      {errorMessage && (
        <p id={errorId} role="alert" className="mt-1 text-[10px] font-mono text-rose-300">
          {errorMessage}
        </p>
      )}

      {open && (
        <div
          id={listboxId}
          role="listbox"
          aria-label={ariaLabel}
          className="kv-popover-tl absolute left-0 top-full mt-1 z-30 min-w-full w-max max-w-[360px] max-h-72 overflow-y-auto rounded-md border border-[var(--color-control-border)] bg-slate-900 py-1 shadow-xl font-mono text-xs"
        >
          {showEmptyRow && emptyOptionLabel && (
            <div
              ref={(el) => {
                if (el) optionRefs.current.set(0, el);
                else optionRefs.current.delete(0);
              }}
              id={`${id}-option-0`}
              role="option"
              aria-selected={currentSelected === ''}
              onMouseDown={(e) => e.preventDefault()}
              onMouseEnter={() => setActiveIndex(0)}
              onClick={() =>
                commitOption({
                  index: 0,
                  optionId: `${id}-option-0`,
                  kind: 'empty',
                  value: '',
                })
              }
              className={`w-full px-2.5 py-1.5 cursor-pointer text-left flex items-center justify-between gap-3 transition-colors ${
                safeActiveIndex === 0
                  ? 'bg-slate-800 text-cyan-200 outline-1 outline-cyan-400/50'
                  : currentSelected === ''
                    ? 'bg-cyan-500/15 text-cyan-300'
                    : 'text-slate-200 hover:bg-slate-800'
              }`}
            >
              <span>{emptyOptionLabel}</span>
            </div>
          )}

          {hasMenuItems ? (
            groupedOptions.map(([group, items], gIdx) => {
              const groupLabelId = group ? `${id}-group-${gIdx}` : undefined;
              const renderedItems = items.map((opt) => {
                const idx = runningIdx++;
                const optId = `${id}-option-${idx}`;
                const selected = currentSelected === opt.value;
                const isActive = safeActiveIndex === idx;
                return (
                  <div
                    key={`${group}:${opt.value}`}
                    ref={(el) => {
                      if (el) optionRefs.current.set(idx, el);
                      else optionRefs.current.delete(idx);
                    }}
                    id={optId}
                    role="option"
                    aria-selected={selected}
                    onMouseDown={(e) => e.preventDefault()}
                    onMouseEnter={() => setActiveIndex(idx)}
                    onClick={() =>
                      commitOption({
                        index: idx,
                        optionId: optId,
                        kind: 'option',
                        value: opt.value,
                      })
                    }
                    className={`w-full px-2.5 py-1.5 cursor-pointer text-left flex items-center justify-between gap-3 transition-colors ${
                      isActive
                        ? 'bg-slate-800 text-cyan-200 outline-1 outline-cyan-400/50'
                        : selected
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
                  </div>
                );
              });

              if (!group) {
                return <React.Fragment key="__ungrouped">{renderedItems}</React.Fragment>;
              }

              return (
                <div key={group} role="group" aria-labelledby={groupLabelId}>
                  <div
                    id={groupLabelId}
                    className="px-2.5 pt-2 pb-1 text-[10px] uppercase tracking-wider text-slate-400 border-t border-slate-800/80 first:border-t-0"
                  >
                    {group}
                  </div>
                  {renderedItems}
                </div>
              );
            })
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
