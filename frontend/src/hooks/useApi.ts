import { useCallback, useEffect, useState } from 'react';
import type { Dispatch, SetStateAction } from 'react';
import { errorMessage } from '../api/client';

export interface ApiState<T> {
  /** Last successful response; kept when a later request fails. */
  data: T | undefined;
  /** Message of the latest request if it failed. */
  error: string | undefined;
  loading: boolean;
  reload: () => void;
  setData: Dispatch<SetStateAction<T | undefined>>;
}

/**
 * Loads data on mount and, with pollMs > 0, again that long after each response.
 * The fetcher must have a stable identity.
 */
export function useApi<T>(fetcher: (signal: AbortSignal) => Promise<T>, pollMs = 0): ApiState<T> {
  const [data, setData] = useState<T | undefined>(undefined);
  const [error, setError] = useState<string | undefined>(undefined);
  const [loading, setLoading] = useState(true);
  const [generation, setGeneration] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    let timer: number | undefined;

    const load = async () => {
      try {
        const result = await fetcher(controller.signal);
        if (controller.signal.aborted) return;
        setData(() => result);
        setError(undefined);
      } catch (cause) {
        if (controller.signal.aborted) return;
        setError(errorMessage(cause));
      }
      setLoading(false);
      if (pollMs > 0) {
        timer = window.setTimeout(() => void load(), pollMs);
      }
    };
    void load();

    return () => {
      controller.abort();
      window.clearTimeout(timer);
    };
  }, [fetcher, pollMs, generation]);

  const reload = useCallback(() => {
    setLoading(true);
    setGeneration((value) => value + 1);
  }, []);

  return { data, error, loading, reload, setData };
}
