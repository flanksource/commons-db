import type { QueryPlan } from "@flanksource/clicky-ui";
import { mountPath } from "./mount";
import { readRecording, type RecordedRows } from "./recordings";

export type TraceState =
  | "idle"
  | "starting"
  | "running"
  | "stopping"
  | "stopped"
  | "error";

export type SessionInfo = {
  id: string;
  state: string;
  profile?: string;
  startedAt?: string;
  stopAt?: string;
  error?: string;
  warnings?: string[];
  /** Set once the trace has stored anything. */
  events?: { stream: string };
  eventsAvailable?: boolean;
};

/** One captured event, as the server stores it. */
export type TraceEvent = {
  timestamp: string;
  name: string;
  sql: string;
  rawStatement: string;
  durationMs: number;
  cpuMs: number;
  logicalReads: number;
  writes: number;
  rowCount: number;
  database: string;
  username: string;
  clientApp: string;
  errorMessage: string;
};

export type TraceRow = TraceEvent & { key: string };

export const statementOf = (row: TraceEvent) => row.sql || row.rawStatement;

export type TraceSnapshot = { session: SessionInfo; recorded: RecordedRows<TraceEvent> };

/** What a trace is started with, by property of its schema; an unset one is left out. */
export type TraceFilters = Record<string, string | string[]>;

export type TraceProperty = {
  type?: string;
  title?: string;
  description?: string;
  format?: string;
  default?: string;
  items?: { enum?: string[] };
  /** Where the choices come from when the schema cannot name them. */
  "x-options"?: "databases";
  "x-suggestions"?: string[];
};

export type TraceSchema = { properties: Record<string, TraceProperty>; "x-order"?: string[] };

const TERMINAL_STATES = new Set([
  "completed",
  "complete",
  "done",
  "stopped",
  "interrupted",
  "failed",
  "error",
  "cancelled",
  "canceled",
]);

async function requestJSON<T>(url: string, init?: RequestInit): Promise<T> {
  const response = await fetch(url, init);
  if (!response.ok)
    throw new Error(
      (await response.text()).trim() || `Request failed: ${response.status}`,
    );
  return response.json() as Promise<T>;
}

export async function stopSession(sessionID: string): Promise<void> {
  const response = await fetch(
    `${mountPath}/api/v1/sessions/${encodeURIComponent(sessionID)}/stop`,
    { method: "POST" },
  );
  if (!response.ok)
    throw new Error(
      (await response.text()).trim() || `Stop failed: ${response.status}`,
    );
}

const sessionsURL = (connectionID: string) =>
  `${mountPath}/api/v1/connection/${encodeURIComponent(connectionID)}/trace/sessions`;

/** What a trace of the connection can be started with. */
export function fetchTraceSchema(connectionID: string): Promise<TraceSchema> {
  return requestJSON<TraceSchema>(sessionsURL(connectionID), { headers: { Accept: "application/schema+json" } });
}

export function createTraceSession(
  connectionID: string,
  filters: TraceFilters,
): Promise<SessionInfo> {
  return requestJSON<SessionInfo>(sessionsURL(connectionID), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(Object.fromEntries(Object.entries(filters).filter(([, value]) => value.length > 0))),
  });
}

/** The virtual profile a connection's traces are recorded under. */
export const traceProfile = (connectionID: string) => `connection-${connectionID}-sql-xevent`;

/** Reads a connection's trace, and the events stored since `held` was read. */
export async function fetchTraceSnapshot(
  connectionID: string,
  sessionID: string,
  held: RecordedRows<TraceEvent> | undefined,
  signal: AbortSignal,
): Promise<TraceSnapshot> {
  // The session first: once it says it has ended, every event is stored.
  const session = await requestJSON<SessionInfo>(`${mountPath}/api/v1/sessions/${encodeURIComponent(sessionID)}`, { signal });
  if (session.profile !== traceProfile(connectionID)) throw new Error("This trace is of another connection.");
  return { session, recorded: await readRecording<TraceEvent>(sessionID, held, signal, ({ sequence }) => String(sequence)) };
}

/** Estimates the plan of a traced statement, in the database it ran in. */
export function estimatePlan(connectionID: string, row: TraceRow): Promise<{ plan: string; parsed: QueryPlan }> {
  return requestJSON(`${mountPath}/api/v1/connection/${encodeURIComponent(connectionID)}/browser/explain`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ sql: statementOf(row), database: row.database }),
  });
}

export function isTerminalSession(session: SessionInfo): boolean {
  return TERMINAL_STATES.has(session.state.toLowerCase());
}

export function errorMessage(reason: unknown, fallback: string): string {
  return reason instanceof Error ? reason.message : fallback;
}
