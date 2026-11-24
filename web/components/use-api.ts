"use client";

import { useCallback, useEffect, useState } from "react";
import { api } from "@/lib/api";

type State<T> = { path: string | null; data?: T; error?: Error };

// useApi loads a GET path through the proxy, and with pollMs reloads it on
// that interval while the tab is visible. A null path loads nothing. Data
// from a previous path is kept on screen until the new path answers.
export function useApi<T>(path: string | null, pollMs?: number) {
  const [state, setState] = useState<State<T>>({ path: null });
  const [tick, setTick] = useState(0);

  useEffect(() => {
    if (path === null) {
      return;
    }
    const ctl = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    const load = () => {
      if (pollMs && document.hidden) {
        timer = setTimeout(load, pollMs);
        return;
      }
      api<T>(path, { signal: ctl.signal })
        .then((data) => setState({ path, data }))
        .catch((error: unknown) => {
          if (!ctl.signal.aborted) {
            setState((s) => ({ ...s, path, error: error instanceof Error ? error : new Error(String(error)) }));
          }
        })
        .finally(() => {
          if (pollMs && !ctl.signal.aborted) {
            timer = setTimeout(load, pollMs);
          }
        });
    };
    load();
    return () => {
      ctl.abort();
      clearTimeout(timer);
    };
  }, [path, pollMs, tick]);

  const reload = useCallback(() => setTick((t) => t + 1), []);
  const current = state.path === path;
  return {
    data: state.data,
    error: current ? state.error : undefined,
    loading: path !== null && (!current || (state.data === undefined && state.error === undefined)),
    reload,
  };
}
