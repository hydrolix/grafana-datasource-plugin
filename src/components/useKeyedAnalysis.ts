import { useEffect, useRef, useState } from "react";
import { logError } from "@grafana/runtime";
import { v4 } from "uuid";

export interface KeyedAnalysis<Result, State> {
  /** What is analyzed; a result stored for another key is stale. */
  key: string;
  enabled: boolean;
  /** Waits this long after the key or enabled flag last changed; 0 runs at once. */
  debounceMs: number;
  /** Resolves to undefined when cancelled by a newer request. */
  run: (requestId: string) => Promise<Result | undefined>;
  toState: (result: Result) => State;
  failureState: (error: Error) => State;
  refId: string;
  /** logError source for a failed request. */
  source: string;
}

/**
 * Runs an analysis backend request for each key while enabled and returns the
 * state stored for the current key, or undefined until it arrives.
 */
export function useKeyedAnalysis<Result, State>(
  analysis: KeyedAnalysis<Result, State>
): State | undefined {
  const { key, enabled, debounceMs } = analysis;
  const [stored, setStored] = useState<{ key: string; state: State }>();
  const latestKey = useRef(key);
  useEffect(() => {
    latestKey.current = key;
  }, [key]);
  const latestAnalysis = useRef(analysis);
  useEffect(() => {
    latestAnalysis.current = analysis;
  });
  // A stable requestId lets backendSrv cancel superseded requests.
  const requestId = useRef(v4());
  useEffect(() => {
    if (!enabled) {
      return;
    }
    const analyze = async () => {
      const { run, toState, failureState, refId, source } =
        latestAnalysis.current;
      let state: State;
      try {
        const result = await run(requestId.current);
        // Cancelled by a newer request, which will report instead.
        if (!result) {
          return;
        }
        state = toState(result);
      } catch (caught) {
        const error =
          caught instanceof Error ? caught : new Error(String(caught));
        logError(error, { refId, source });
        state = failureState(error);
      }
      // A late response must not replace a newer result.
      if (key === latestKey.current) {
        setStored({ key, state });
      }
    };
    if (debounceMs === 0) {
      analyze();
      return;
    }
    const timer = setTimeout(analyze, debounceMs);
    return () => clearTimeout(timer);
  }, [key, enabled, debounceMs]);
  return stored?.key === key ? stored.state : undefined;
}
