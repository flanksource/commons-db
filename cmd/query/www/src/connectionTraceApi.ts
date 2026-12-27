import type { QueryPlan } from "@flanksource/clicky-ui";
import { mountPath } from "./mount";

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
  error?: string;
};

export type TraceRow = {
  timestamp?: string;
  statement?: string;
  name?: string;
  duration?: number;
  cpu_time?: number;
  logical_reads?: number;
  writes?: number;
  row_count?: number;
  database_name?: string;
  username?: string;
  client_app_name?: string;
  error_message?: string;
};

export type TraceSnapshot = { session: SessionInfo; rows: TraceRow[] };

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

/** Reads a trace session's state together with the events captured so far. */
export async function fetchTraceSnapshot(
  sessionID: string,
): Promise<TraceSnapshot> {
  const base = `${mountPath}/api/v1/sessions/${encodeURIComponent(sessionID)}`;
  const [session, rows] = await Promise.all([
    requestJSON<SessionInfo>(base),
    requestJSON<TraceRow[]>(`${base}/result`),
  ]);
  return { session, rows };
}

/** Estimates the plan of a traced statement, in the database it ran in. */
export function estimatePlan(connectionID: string, row: TraceRow): Promise<{ plan: string; parsed: QueryPlan }> {
  return requestJSON(`${mountPath}/api/v1/connection/${encodeURIComponent(connectionID)}/browser/explain`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ sql: row.statement, database: row.database_name }),
  });
}

export function isTerminalSession(session: SessionInfo): boolean {
  return TERMINAL_STATES.has(session.state.toLowerCase());
}

export function errorMessage(reason: unknown, fallback: string): string {
  return reason instanceof Error ? reason.message : fallback;
}

export function formatDuration(value?: number): string {
  if (value == null) return "—";
  if (value < 1_000_000) return `${(value / 1_000).toFixed(1)} µs`;
  if (value < 1_000_000_000) return `${(value / 1_000_000).toFixed(1)} ms`;
  return `${(value / 1_000_000_000).toFixed(2)} s`;
}

/**
 * Keys rows by their content plus the occurrence number of identical rows,
 * so a re-polled result keeps each row's identity without relying on position.
 */
export function keyTraceRows(
  rows: TraceRow[],
): { key: string; row: TraceRow }[] {
  const seen = new Map<string, number>();
  return rows.map((row) => {
    const signature = [
      row.timestamp,
      row.name,
      row.statement,
      row.error_message,
      row.duration,
      row.database_name,
      row.username,
    ].join("|");
    const occurrence = seen.get(signature) ?? 0;
    seen.set(signature, occurrence + 1);
    return { key: `${signature}#${occurrence}`, row };
  });
}
