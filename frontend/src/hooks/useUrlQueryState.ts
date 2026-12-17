import { useCallback, useEffect, useRef, useState } from 'react';
import { parseHashLocation, updateHashQueryParams } from '../lib/urlState';

export interface UrlQueryFieldSpec<T> {
  defaultValue: T;
  parse: (raw: string | null) => T;
  serialize: (value: T) => string | null;
}

/**
 * Synchronizes a view's filter/state object with hash query parameters (`#/tab?k=v`).
 * Reads initial values from `window.location.hash` on mount and persists updates with
 * `history.replaceState` without disturbing global `ns`/`win`/`from`/`to` parameters.
 */
export function useUrlQueryState<T extends Record<string, unknown>>(
  specs: { [K in keyof T]: UrlQueryFieldSpec<T[K]> },
  enabled: boolean = true,
) {
  const specsRef = useRef(specs);
  specsRef.current = specs;

  const readFromHash = useCallback((): T => {
    const hash = typeof window !== 'undefined' ? window.location.hash || '' : '';
    const { params } = parseHashLocation(hash);
    const out = {} as T;
    for (const key of Object.keys(specsRef.current) as (keyof T)[]) {
      const spec = specsRef.current[key];
      const raw = params.get(String(key));
      out[key] = raw === null ? spec.defaultValue : spec.parse(raw);
    }
    return out;
  }, []);

  const [state, setState] = useState<T>(readFromHash);

  useEffect(() => {
    if (!enabled || typeof window === 'undefined') return;
    const onHashChange = () => {
      setState(readFromHash());
    };
    window.addEventListener('hashchange', onHashChange);
    return () => window.removeEventListener('hashchange', onHashChange);
  }, [enabled, readFromHash]);

  const setFields = useCallback(
    (patch: Partial<T> | ((prev: T) => T)) => {
      setState((prev) => {
        const next = typeof patch === 'function' ? patch(prev) : { ...prev, ...patch };
        if (enabled) {
          const updates: Record<string, string | null> = {};
          for (const key of Object.keys(specsRef.current) as (keyof T)[]) {
            const spec = specsRef.current[key];
            const serialized = spec.serialize(next[key]);
            const defaultSerialized = spec.serialize(spec.defaultValue);
            updates[String(key)] = serialized && serialized !== defaultSerialized ? serialized : null;
          }
          updateHashQueryParams(updates, 'replace');
        }
        return next;
      });
    },
    [enabled],
  );

  return [state, setFields, readFromHash] as const;
}
