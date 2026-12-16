import {
  SessionsCatalog,
  SqlServerTraceView,
  isSessionTerminal,
} from "@flanksource/clicky-ui";
import { browserBaseUrl, useInspection } from "@flanksource/clicky-ui/profiles";
import { useState } from "react";
import { emptyTraceFilters, type TraceFilters } from "./connectionTraceApi";
import { TraceFilterFields } from "./connectionTraceFilters";
import { TraceTable, traceLink, type TraceHost } from "./connectionTraceTable";
import { useTraceSession } from "./useTraceSession";

/** Owns one SQL Server trace session and tears it down with its connection view. */
type ConnectionTraceProps = TraceHost & {
  defaultDatabase?: string;
  selected?: string | undefined;
  href: (id?: string) => string;
  onSelect: (id?: string) => void;
  visible: boolean;
};
export function ConnectionTrace({
  id,
  client,
  defaultDatabase,
  selected,
  href,
  onSelect,
  onEditor,
  visible,
}: ConnectionTraceProps) {
  const [filters, setFilters] = useState<TraceFilters>(() =>
    emptyTraceFilters(defaultDatabase ?? ""),
  );
  const inspection = useInspection({
    cacheKey: "connection-browser-inspection",
    id,
    baseUrl: browserBaseUrl(id),
    enabled: visible,
    database: "",
    fallbackDatabase: defaultDatabase ?? "",
    target: "",
  });
  const trace = useTraceSession(id, selected, onSelect);
  const { state, error, sessionID, hasActiveSession } = trace;
  const { session } = trace;
  if (!visible) return null;
  const busy = state === "starting" || state === "stopping" || hasActiveSession;
  const config = (
    <div className="flex flex-wrap items-end gap-3">
      <TraceFilterFields
        filters={filters}
        onChange={(change) =>
          setFilters((current) => ({ ...current, ...change }))
        }
        disabled={busy}
        inspection={inspection}
      />
      <button
        className="h-8 rounded-md bg-primary px-4 text-sm text-primary-foreground disabled:opacity-50"
        disabled={busy}
        onClick={() => void trace.start(filters)}
      >
        Start
      </button>
      {busy && !session && (
        <button
          disabled={state === "stopping"}
          onClick={() => void trace.stop()}
        >
          Stop
        </button>
      )}
    </div>
  );
  return (
    <div className="flex h-[calc(100dvh-14rem)] min-h-80 min-w-0 flex-col gap-2 text-sm">
      {error && (
        <div role="alert" className="text-destructive">
          {error}
          {sessionID && (
            <button className="ml-2 underline" onClick={trace.retryPolling}>
              Retry polling
            </button>
          )}
        </div>
      )}
      {sessionID && !hasActiveSession && (
        <button className="self-start text-xs underline" onClick={trace.clear}>
          All connection traces
        </button>
      )}
      {!sessionID ? (
        <>
          {config}
          <h3 className="font-medium">Recorded traces</h3>
          <SessionsCatalog
            client={client}
            renderLink={traceLink}
            lockedValues={{ profile: `connection-${id}-sql-xevent` }}
            title="Connection traces"
            getRowDetailHref={href}
            urlState={{ prefix: "captures" }}
          />
        </>
      ) : session ? (
        <>
          <details>
            <summary className="cursor-pointer text-xs">
              Capture settings
            </summary>
            {config}
          </details>
          <SqlServerTraceView
            session={session}
            getSessionHref={href}
            onStop={() => void trace.stop()}
            onExtend={(ms) => void trace.extend(ms)}
            onRestart={trace.clear}
            pendingAction={
              state === "stopping" && !isSessionTerminal(session.state)
                ? "stop"
                : null
            }
          >
            <TraceTable
              session={session}
              client={client}
              id={id}
              onEditor={onEditor}
            />
          </SqlServerTraceView>
        </>
      ) : (
        !error && (
          <p>
            Loading trace…{" "}
            {hasActiveSession && (
              <button onClick={() => void trace.stop()}>Stop</button>
            )}
          </p>
        )
      )}
    </div>
  );
}
