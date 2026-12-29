import { Button, FilterBar, StatusDot, type StatusDotStatus } from "@flanksource/clicky-ui";
import { browserBaseUrl, useInspection } from "@flanksource/clicky-ui/profiles";
import { useQuery } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { errorMessage, fetchTraceSchema, isTerminalSession, type SessionInfo, type TraceFilters, type TraceState } from "./connectionTraceApi";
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

/** Starts, shows and stops the traces of one SQL Server connection. */
export function ConnectionTrace({
  id,
  defaultDatabase,
  selected,
  onSelect,
  onEditor,
  earlier,
}: {
  id: string;
  defaultDatabase?: string;
  /** The trace shown, by session id. */
  selected: string | undefined;
  onSelect: (session: string | undefined) => void;
  /** Opens a statement in the query editor, in the database it ran in. */
  onEditor: (query: string, database: string) => void;
  /** The connection's earlier traces, listed while none is shown. */
  earlier?: ReactNode;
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
  const trace = useTraceSession(id, { selected, onSelect });
  const { state, error } = trace;
  const busy =
    state === "starting" || state === "running" || state === "stopping";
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
        trailing={<TraceControls trace={trace} selected={selected} filters={filters} busy={busy} />}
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
      {trace.session?.warnings?.map((warning) => (
        <p key={warning} role="status" className="text-sm text-muted-foreground">{warning}</p>
      ))}
      {!selected && state === "idle" && earlier ? (
        earlier
      ) : (
        <TraceTable id={id} rows={trace.rows} empty={emptyTrace(selected, trace.session)} onEditor={onEditor} />
      )}
    </div>
  );
}

function emptyTrace(selected: string | undefined, session: SessionInfo | undefined): string {
  if (!selected) return "Configure filters and start a trace.";
  if (!session) return "Loading the trace…";
  if (!isTerminalSession(session)) return "No trace events yet.";
  return session.events && session.eventsAvailable === false ? "This trace's events are no longer stored." : "This trace captured no events.";
}

function TraceControls({ trace, selected, filters, busy }: {
  trace: ReturnType<typeof useTraceSession>;
  selected: string | undefined;
  filters: TraceFilters;
  busy: boolean;
}) {
  const { state, hasActiveSession } = trace;
  const canStart = !busy && !hasActiveSession;
  const canStop = state === "starting" || state === "running" || hasActiveSession;
  return (
    <>
      <StatusDot
        status={STATE_STATUS[state]}
        title={selected ? `Trace ${state}, session ${selected}` : `Trace ${state}`}
      />
      {selected && !hasActiveSession ? <Button size="sm" variant="ghost" onClick={trace.close}>All traces</Button> : null}
      {state === "error" && hasActiveSession ? (
        <Button size="sm" variant="outline" onClick={trace.retryPolling}>Retry polling</Button>
      ) : null}
      <Button size="sm" disabled={!canStart} onClick={() => void trace.start(filters)}>Start</Button>
      <Button size="sm" variant="outline" disabled={!canStop} onClick={() => void trace.stop()}>Stop</Button>
    </>
  );
}
