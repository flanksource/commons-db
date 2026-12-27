import { Button, FilterBar, StatusDot, type StatusDotStatus } from "@flanksource/clicky-ui";
import { browserBaseUrl, useInspection } from "@flanksource/clicky-ui/profiles";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { errorMessage, fetchTraceSchema, type TraceFilters, type TraceState } from "./connectionTraceApi";
import { traceFilters } from "./connectionTraceFilters";
import { TraceTable } from "./connectionTraceTable";
import { useTraceSession } from "./useTraceSession";

const STATE_STATUS: Record<TraceState, StatusDotStatus> = {
  idle: "neutral",
  starting: "info",
  running: "success",
  stopping: "info",
  stopped: "neutral",
  error: "error",
};

/** Owns one SQL Server trace session and tears it down with its connection view. */
export function ConnectionTrace({
  id,
  defaultDatabase,
}: {
  id: string;
  defaultDatabase?: string;
}) {
  const [filters, setFilters] = useState<TraceFilters>((): TraceFilters =>
    defaultDatabase ? { database: defaultDatabase } : {},
  );
  const schema = useQuery({
    queryKey: ["trace-schema", id],
    queryFn: () => fetchTraceSchema(id),
    staleTime: Infinity,
    retry: false,
  });
  const inspection = useInspection({
    cacheKey: "connection-browser-inspection",
    id,
    baseUrl: browserBaseUrl(id),
    enabled: true,
    database: "",
    fallbackDatabase: defaultDatabase ?? "",
    target: "",
  });
  const trace = useTraceSession(id);
  const { state, error, sessionID, hasActiveSession } = trace;
  const busy =
    state === "starting" || state === "running" || state === "stopping";
  const canStart = !busy && !hasActiveSession;
  const canStop = state === "starting" || hasActiveSession;
  return (
    <div className="flex h-full min-h-0 flex-col gap-3">
      <FilterBar
        overflowMode="wrap"
        filters={
          schema.data
            ? traceFilters({
                schema: schema.data,
                filters,
                onChange: (change) => setFilters((current) => ({ ...current, ...change })),
                disabled: busy,
                databases: inspection.databases,
              })
            : []
        }
        trailing={
          <>
            <StatusDot
              status={STATE_STATUS[state]}
              title={sessionID ? `Trace ${state}, session ${sessionID}` : `Trace ${state}`}
            />
            {state === "error" && hasActiveSession ? (
              <Button size="sm" variant="outline" onClick={trace.retryPolling}>Retry polling</Button>
            ) : null}
            <Button size="sm" disabled={!canStart} onClick={() => void trace.start(filters)}>Start</Button>
            <Button size="sm" variant="outline" disabled={!canStop} onClick={() => void trace.stop()}>Stop</Button>
          </>
        }
      />
      {schema.error ? (
        <p role="alert" className="text-sm text-destructive">
          Could not load the filters: {errorMessage(schema.error, "unknown error")}. Start still traces with the defaults.
        </p>
      ) : null}
      {inspection.error ? (
        <p role="alert" className="text-sm text-destructive">
          Could not load databases. Type one, or keep the connection's default.
        </p>
      ) : null}
      {error ? (
        <div
          role="alert"
          className="rounded-md border border-destructive/40 bg-destructive/5 px-3 py-2 text-sm text-destructive"
        >
          {error}
        </div>
      ) : null}
      <TraceTable id={id} rows={trace.rows} idle={state === "idle"} />
    </div>
  );
}
