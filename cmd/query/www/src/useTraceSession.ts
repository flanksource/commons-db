import type { SessionInfo } from "@flanksource/clicky-ui";
import { useQuery } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";
import {
  createTraceSession,
  errorMessage,
  fetchTraceSession,
  extendTrace,
  isTerminalSession,
  stopSession,
  type TraceFilters,
  type TraceState,
} from "./connectionTraceApi";

const POLL_INTERVAL_MS = 1_000;

type View = { state: TraceState; error: string };

/** Folds the latest poll outcome over the state the user's actions put the trace in. */
function traceView(
  phase: TraceState,
  actionError: string,
  poll: { data?: SessionInfo; error: unknown; isError: boolean },
): View {
  const session = poll.data;
  if (session && isTerminalSession(session)) {
    const failed =
      session.error ||
      ["failed", "error"].includes(session.state.toLowerCase());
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
  return { state: phase, error: actionError };
}

/** Owns one SQL Server trace session and tears it down with its connection view. */
export function useTraceSession(
  connectionID: string,
  selected: string | undefined,
  onSelect: (id: string | undefined) => void,
) {
  const [phase, setPhase] = useState<TraceState>("idle");
  const [owned, setOwned] = useState<string>();
  const sessionID = owned ?? selected;
  const [actionError, setActionError] = useState("");
  const sessionRef = useRef<string>();
  const startPending = useRef(false);
  const stopRequested = useRef(false);
  const mounted = useRef(true);
  const stopping = useRef<{ id: string; request: Promise<void> }>();

  // Stop can race with navigation or a pending Start completing.
  const requestStop = useCallback((id: string) => {
    if (stopping.current?.id === id) return stopping.current.request;
    const request = stopSession(id).catch((error) => {
      if (stopping.current?.id === id) stopping.current = undefined;
      throw error;
    });
    stopping.current = { id, request };
    return request;
  }, []);

  const poll = useQuery({
    queryKey: ["trace-session", connectionID, sessionID],
    enabled: Boolean(sessionID),
    queryFn: async () => {
      const session = await fetchTraceSession(sessionID!);
      if (
        session.profile !== `connection-${connectionID}-sql-xevent` ||
        session.id !== sessionID
      )
        throw new Error("This trace belongs to a different connection");
      if (isTerminalSession(session) && sessionRef.current === session.id)
        sessionRef.current = undefined;
      return session;
    },
    refetchInterval: (query) =>
      query.state.status === "error" ||
      (query.state.data && isTerminalSession(query.state.data))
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
    const active = sessionRef.current ?? sessionID;
    if (!active) {
      if (startPending.current) setPhase("stopping");
      return;
    }
    setPhase("stopping");
    try {
      await requestStop(active);
      if (mounted.current) {
        setActionError("");
        void poll.refetch();
      }
    } catch (reason) {
      if (mounted.current) {
        setActionError(errorMessage(reason, "Failed to stop trace"));
        setPhase("error");
      }
    }
  }, [sessionID, poll.refetch, requestStop]);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      stopRequested.current = true;
      const active = sessionRef.current;
      if (active) {
        void requestStop(active).catch((reason) =>
          console.error("Could not stop connection trace", reason),
        );
      }
    };
  }, [requestStop]);

  const start = async (filters: TraceFilters) => {
    if (startPending.current || sessionRef.current) return;
    startPending.current = true;
    stopRequested.current = false;
    setPhase("starting");
    setActionError("");
    setOwned(undefined);
    onSelect(undefined);
    try {
      const created = await createTraceSession(connectionID, filters);
      sessionRef.current = created.id;
      if (!mounted.current) {
        await requestStop(created.id).catch((reason) =>
          console.error("Could not stop connection trace", reason),
        );
        return;
      }
      setOwned(created.id);
      onSelect(created.id);
      if (stopRequested.current) {
        setPhase("stopping");
        await requestStop(created.id);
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
  return {
    state: view.state,
    error: view.error,
    sessionID,
    session: poll.data,
    clear: () => {
      setOwned(undefined);
      onSelect(undefined);
      setPhase("idle");
      setActionError("");
    },
    extend: async (ms: number) => {
      if (!sessionID) return;
      try {
        await extendTrace(sessionID, ms);
        setActionError("");
        void poll.refetch();
      } catch (reason) {
        setActionError(errorMessage(reason, "Failed to extend trace"));
      }
    },
    hasActiveSession: Boolean(sessionRef.current),
    start,
    stop,
    retryPolling,
  };
}
