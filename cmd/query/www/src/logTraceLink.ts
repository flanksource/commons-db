import type { ProfileDocument } from "./reconcileModel";
import { profileForSurface, profileSlug } from "./reconcileModel";
import type { ConnectionRow } from "./connectionRowsQuery";
import { CONNECTION_OVERRIDE_PARAM } from "./surfaceLockedValues";
import { effectiveProfileConnection, effectiveProfileParams, resolveConnectionReference } from "./profileConnectionFilter";

/** How far either side of a log line its trace is looked for. */
const WINDOW_MS = 60 * 60 * 1000;
const DAY_MS = 24 * WINDOW_MS;
const WINDOW_OFFSETS = new Map([["time-from", -WINDOW_MS], ["time-to", WINDOW_MS]]);

const nameOf = (document: ProfileDocument) => (typeof document.profile === "string" ? document.profile : "");

/**
 * The traces profile that shows the traces a logs profile's lines belong to:
 * one reading the same connection, else the only one there is. With several on
 * other connections none is chosen, since a guess would open an empty trace; nor
 * is one when the reader switched the logs to a source no traces profile reads.
 */
export function tracesProfileFor(
  logsSurfaceKey: string,
  profiles: readonly ProfileDocument[],
  { source, connections = [] }: { source?: string | undefined; connections?: readonly ConnectionRow[] } = {},
): ProfileDocument | undefined {
  const logs = profileForSurface([...profiles], logsSurfaceKey);
  if (!logs) return undefined;
  const traces = profiles
    .filter((document) => document.render === "traces" && nameOf(document))
    .sort((a, b) => nameOf(a).localeCompare(nameOf(b)));
  const canonical = (reference: string | undefined) =>
    reference && (resolveConnectionReference(reference, connections) ?? reference);
  const connection = canonical(source ?? effectiveProfileConnection(logs, profiles));
  return (
    traces.find((document) => connection && canonical(effectiveProfileConnection(document, profiles)) === connection) ??
    (traces.length === 1 && !source ? traces[0] : undefined)
  );
}

/**
 * The route that opens a trace in a traces profile, over the time around the line that named it, on
 * `connection` when the line was read from one the page names rather than the profile's own.
 */
export function logTraceRoute(
  traces: ProfileDocument,
  traceId: string,
  timestamp: string,
  { profiles, connection }: { profiles: readonly ProfileDocument[]; connection?: string | undefined },
): string {
  const query = new URLSearchParams();
  if (connection) query.set(CONNECTION_OVERRIDE_PARAM, connection);
  const at = new Date(timestamp).getTime();
  if (timestamp && !Number.isNaN(at)) {
    for (const { name, role, type } of effectiveProfileParams(traces, profiles)) {
      const offset = WINDOW_OFFSETS.get(role ?? "");
      if (!name || offset === undefined) continue;
      // The server keeps only the day of a date, and an end day is exclusive.
      const day = type === "date" && role === "time-to" ? DAY_MS : 0;
      query.set(name, new Date(at + offset + day).toISOString());
    }
  }
  query.set("trace", traceId);
  return `/profile-${profileSlug(nameOf(traces))}?${query}`;
}
