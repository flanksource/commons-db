import {
  parseSessionInfo,
  type SessionInfo,
  type SqlServerEvent,
  type QueryPlan,
} from "@flanksource/clicky-ui";
import { mountPath } from "./mount";

export type TraceState =
  | "idle"
  | "starting"
  | "running"
  | "stopping"
  | "stopped"
  | "error";

export type TraceFilters = {
  database: string;
  users: string;
  apps: string;
  hosts: string;
  events: string;
  minDuration: string;
  maxDuration: string;
};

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

export function emptyTraceFilters(database: string): TraceFilters {
  return {
    database,
    users: "",
    apps: "",
    hosts: "",
    events: "",
    minDuration: "",
    maxDuration: "5m",
  };
}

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

function list(value: string): string[] | undefined {
  const values = value
    .split(",")
    .map((item) => item.trim())
    .filter(Boolean);
  return values.length ? values : undefined;
}

function startBody(filters: TraceFilters) {
  const { database, minDuration, maxDuration } = filters;
  return {
    ...(database.trim() ? { database: database.trim() } : {}),
    ...(list(filters.users) ? { users: list(filters.users) } : {}),
    ...(list(filters.apps) ? { apps: list(filters.apps) } : {}),
    ...(list(filters.hosts) ? { hosts: list(filters.hosts) } : {}),
    ...(list(filters.events) ? { events: list(filters.events) } : {}),
    ...(minDuration.trim() ? { minDuration: minDuration.trim() } : {}),
    duration: maxDuration.trim() || "5m",
  };
}

export function createTraceSession(
  connectionID: string,
  filters: TraceFilters,
): Promise<SessionInfo> {
  return requestJSON<SessionInfo>(
    `${mountPath}/api/v1/connection/${encodeURIComponent(connectionID)}/trace/sessions`,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(startBody(filters)),
    },
  );
}

export async function fetchTraceSession(id: string): Promise<SessionInfo> {
  return parseSessionInfo(
    await requestJSON<unknown>(
      `${mountPath}/api/v1/sessions/${encodeURIComponent(id)}`,
    ),
    "connection trace",
  );
}

export function extendTrace(id: string, duration: number) {
  return requestJSON<SessionInfo>(
    `${mountPath}/api/v1/sessions/${encodeURIComponent(id)}/extend?duration=${duration}ms`,
    { method: "POST" },
  );
}

export function explainEvent(id: string, event: SqlServerEvent) {
  return requestJSON<{ plan: string; parsed: QueryPlan }>(
    `${mountPath}/api/v1/connection/${encodeURIComponent(id)}/browser/explain`,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        sql: event.statement || event.raw_statement,
        database: event.database_name,
      }),
    },
  );
}

export function isTerminalSession(session: SessionInfo): boolean {
  return TERMINAL_STATES.has(session.state.toLowerCase());
}

export function errorMessage(reason: unknown, fallback: string): string {
  return reason instanceof Error ? reason.message : fallback;
}
