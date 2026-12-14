import { useMutation } from "@tanstack/react-query";
import {
  Modal,
  OperationCatalog,
  SqlTraceActions,
  SqlTraceEventDetail,
  SqlTraceSummary,
  SqlQueryPlan,
  sqlEventFromTraceResult,
  sqlTraceTable,
  parseSqlTraceSummary,
  isSessionTerminal,
  type SessionInfo,
  type SessionStreamRef,
  type OperationsApiClient,
  type RenderLink,
  type SqlServerEvent,
} from "@flanksource/clicky-ui";
import { explainEvent } from "./connectionTraceApi";

const surface = "profile-traces-sql-xevent";
export const traceLink: RenderLink = ({
  to,
  children,
  title,
  key,
  className,
}) => (
  <a key={key} href={to} title={title} className={className}>
    {children}
  </a>
);
export type TraceHost = {
  id: string;
  client: OperationsApiClient;
  onEditor: (sql: string, database: string) => void;
};

function EventActions({
  event,
  id,
  onEditor,
}: { event: SqlServerEvent } & Pick<TraceHost, "id" | "onEditor">) {
  const plan = useMutation({ mutationFn: () => explainEvent(id, event) });
  const sql = event.statement || event.raw_statement;
  if (!sql) return null;
  return (
    <>
      <SqlTraceActions
        onEditor={() => onEditor(sql, event.database_name)}
        onExplain={() => plan.mutate()}
      />
      <Modal
        open={!plan.isIdle}
        onClose={() => plan.reset()}
        title="Estimated execution plan"
        size="2xl"
      >
        {plan.isPending && <p>Estimating execution plan…</p>}
        {plan.error && <p role="alert">{plan.error.message}</p>}
        {plan.data && (
          <>
            <SqlQueryPlan plan={plan.data.parsed} planXml={plan.data.plan} />
            <details>
              <summary>ShowPlan XML</summary>
              <pre className="overflow-auto text-xs">{plan.data.plan}</pre>
            </details>
          </>
        )}
      </Modal>
    </>
  );
}

function Report({ summary }: { summary: unknown }) {
  if (!summary || typeof summary !== "object" || !("source" in summary))
    return null;
  const source = summary.source;
  if (
    !source ||
    typeof source !== "object" ||
    !("report" in source) ||
    source.report == null
  )
    return null;
  try {
    return <SqlTraceSummary summary={parseSqlTraceSummary(source.report)} />;
  } catch (error) {
    return <p role="alert">{String(error)}</p>;
  }
}

function Events({
  events,
  follow,
  client,
  id,
  onEditor,
}: TraceHost & { events: SessionStreamRef; follow: boolean }) {
  return (
    <OperationCatalog
      {...sqlTraceTable}
      client={client}
      renderLink={traceLink}
      surfaceKey={surface}
      entities={[surface]}
      definition={{
        key: surface,
        title: "SQL events",
        description: "Recorded SQL Server events",
        emptyTitle: "No matching events",
        emptyDescription: "Change the filters to see more events.",
      }}
      lockedValues={{
        stream: events.stream,
        afterSeq: "",
        toSeq: "",
        offset: "",
      }}
      urlState={{ prefix: "tr" }}
      recordedStream={{ generation: events.generation, through: events.to }}
      follow={follow}
      rowDetail={{
        style: "dialog",
        dialogSize: "xl",
        title: (row) =>
          row.sql
            ? `${row.database || "<all>"} · SID ${row.sessionId} · ${row.durationMs}ms`
            : String(row.name),
        render: (row) =>
          row.deadlock ? (
            <pre className="overflow-auto text-xs">
              {JSON.stringify(row.deadlock, null, 2)}
            </pre>
          ) : (
            <SqlTraceEventDetail event={sqlEventFromTraceResult(row)} />
          ),
        footer: (row) =>
          row.sql || row.rawStatement ? (
            <EventActions
              id={id}
              event={sqlEventFromTraceResult(row)}
              onEditor={onEditor}
            />
          ) : null,
      }}
    />
  );
}

export function TraceTable({
  session,
  ...host
}: TraceHost & { session: SessionInfo }) {
  const { events } = session;
  const active = !isSessionTerminal(session.state);
  return (
    <>
      <Report summary={session.summary} />
      {!events ? (
        <p>
          {active
            ? "Waiting for SQL events…"
            : "This capture recorded no events."}
        </p>
      ) : session.eventsAvailable ? (
        <Events
          key={events.stream + ":" + events.generation}
          events={events}
          follow={active && session.localWriter}
          {...host}
        />
      ) : null}
    </>
  );
}
