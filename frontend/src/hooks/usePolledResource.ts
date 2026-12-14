import { useCallback, useEffect, useRef, useState } from 'react';
import { isAbortError } from '../services/api';

interface UsePolledResourceOptions<T> {
  initialData: T;
  refreshCount: number;
  deps: readonly unknown[];
}

/**
 * Coordinates AbortController cancellation, sequence guards, and non-blanking
 * background refreshes across dashboard views.
 */
export function usePolledResource<T>(
  fetcher: (signal: AbortSignal) => Promise<T>,
  { initialData, refreshCount, deps }: UsePolledResourceOptions<T>
) {
  const [data, setData] = useState<T>(initialData);
  const [loading, setLoading] = useState<boolean>(true);
  const [error, setError] = useState<string | null>(null);

  const requestSeq = useRef(0);
  const controllerRef = useRef<AbortController | null>(null);
  const isFirstRender = useRef(true);
  const fetcherRef = useRef(fetcher);
  fetcherRef.current = fetcher;

  const run = useCallback(async (background: boolean) => {
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;

    if (!background) setLoading(true);
    setError(null);
    const seq = ++requestSeq.current;

    try {
      const next = await fetcherRef.current(controller.signal);
      if (seq !== requestSeq.current || controller.signal.aborted) return;
      setData(next);
    } catch (err: unknown) {
      if (seq !== requestSeq.current || controller.signal.aborted || isAbortError(err)) return;
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      if (seq === requestSeq.current && !controller.signal.aborted) {
        setLoading(false);
      }
    }
  }, []);

  useEffect(() => {
    void run(false);
    return () => {
      controllerRef.current?.abort();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps);

  useEffect(() => {
    if (isFirstRender.current) {
      isFirstRender.current = false;
      return;
    }
    void run(true);
  }, [refreshCount, run]);

  const reload = useCallback(() => {
    void run(false);
  }, [run]);

  return { data, setData, loading, error, setError, reload };
}
