import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  createTraceSession,
  errorMessage,
  fetchTraceSnapshot,
  isTerminalSession,
  stopSession,
  type TraceFilters,
  type TraceSnapshot,
  type TraceState,
} from "./connectionTraceApi";

const POLL_INTERVAL_MS = 1_000;

type View = { state: TraceState; error: string };

/** Folds the latest poll outcome over the state the user's actions put the trace in. */
function traceView(
  phase: TraceState,
  actionError: string,
  poll: { data?: TraceSnapshot; error: unknown; isError: boolean },
): View {
  const session = poll.data?.session;
  if (session && isTerminalSession(session)) {
    const failed =
      session.error || ["failed", "error"].includes(session.state.toLowerCase());
    return failed
      ? { state: "error", error: session.error || `Trace ${session.state}` }
      : { state: "stopped", error: actionError };
  }
  if (poll.isError) {
    return {
      state: "error",
      error: errorMessage(poll.error, "Failed to read trace session"),
    };
  }
  // A trace opened by its link runs without this page having started it.
  return { state: session && phase === "idle" ? "running" : phase, error: actionError };
}

/**
 * One SQL Server trace of a connection: the one `selected` names, or the one it
 * starts and then selects. It stops the ones it started when the page goes.
 */
export function useTraceSession(
  connectionID: string,
  { selected, onSelect }: { selected: string | undefined; onSelect: (id: string | undefined) => void },
) {
  const client = useQueryClient();
  const [phase, setPhase] = useState<TraceState>("idle");
  const [actionError, setActionError] = useState("");
  const sessionRef = useRef<string>();
  const startPending = useRef(false);
  const stopRequested = useRef(false);
  const mounted = useRef(true);

  const queryKey = useMemo(() => ["trace-session", connectionID, selected] as const, [connectionID, selected]);
  const poll = useQuery({
    queryKey,
    enabled: Boolean(selected),
    queryFn: async ({ signal }) => {
      const held = client.getQueryData<TraceSnapshot>(queryKey)?.recorded;
      const snapshot = await fetchTraceSnapshot(connectionID, selected!, held, signal);
      if (isTerminalSession(snapshot.session) && sessionRef.current === selected) sessionRef.current = undefined;
      return snapshot;
    },
    refetchInterval: (query) =>
      query.state.status === "error" ||
      (query.state.data && isTerminalSession(query.state.data.session))
        ? false
        : POLL_INTERVAL_MS,
    refetchIntervalInBackground: true,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: false,
    gcTime: 0,
  });

  const stop = useCallback(async () => {
    stopRequested.current = true;
    const active = sessionRef.current ?? selected;
    if (!active) {
      if (startPending.current) setPhase("stopping");
      return;
    }
    setPhase("stopping");
    try {
      await stopSession(active);
      if (mounted.current) setActionError("");
    } catch (reason) {
      if (mounted.current) {
        setActionError(errorMessage(reason, "Failed to stop trace"));
        setPhase("error");
      }
    }
  }, [selected]);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      stopRequested.current = true;
      const active = sessionRef.current;
      if (active) {
        void stopSession(active).catch(() => undefined);
      }
    };
  }, []);

  const start = async (filters: TraceFilters) => {
    if (startPending.current || sessionRef.current) return;
    startPending.current = true;
    stopRequested.current = false;
    setPhase("starting");
    setActionError("");
    onSelect(undefined);
    try {
      const created = await createTraceSession(connectionID, filters);
      sessionRef.current = created.id;
      if (!mounted.current) {
        await stopSession(created.id).catch(() => undefined);
        return;
      }
      onSelect(created.id);
      if (stopRequested.current) {
        setPhase("stopping");
        await stopSession(created.id);
      } else {
        setPhase("running");
      }
    } catch (reason) {
      if (mounted.current) {
        setActionError(errorMessage(reason, "Failed to start trace"));
        setPhase("error");
      }
    } finally {
      startPending.current = false;
    }
  };

  const retryPolling = () => {
    setActionError("");
    setPhase(stopRequested.current ? "stopping" : "running");
    if (poll.isError) void poll.refetch();
  };

  const view = traceView(phase, actionError, poll);
  const recorded = poll.data?.recorded;
  const rows = useMemo(() => [...(recorded?.rows ?? [])].map(([key, row]) => ({ ...row, key })), [recorded]);
  return {
    state: view.state,
    error: view.error,
    session: poll.data?.session,
    rows,
    hasActiveSession: Boolean(sessionRef.current),
    start,
    stop,
    retryPolling,
    /** Closes the trace shown, leaving it running if it is. */
    close: () => {
      setPhase("idle");
      setActionError("");
      onSelect(undefined);
    },
  };
}
