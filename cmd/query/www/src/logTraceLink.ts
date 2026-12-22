import type { ProfileDocument } from "./reconcileModel";
import { profileForSurface, profileSlug } from "./reconcileModel";
import { effectiveProfileConnection } from "./profileConnectionFilter";

/** How far either side of a log line its trace is looked for. */
const WINDOW_MS = 60 * 60 * 1000;
const WINDOW_OFFSETS = new Map([["time-from", -WINDOW_MS], ["time-to", WINDOW_MS]]);

const nameOf = (document: ProfileDocument) => (typeof document.profile === "string" ? document.profile : "");

/**
 * The traces profile that shows the traces a logs profile's lines belong to:
 * one reading the same connection, else the only one there is. With several on
 * other connections none is chosen, since a guess would open an empty trace.
 */
export function tracesProfileFor(
  logsSurfaceKey: string,
  profiles: readonly ProfileDocument[],
): ProfileDocument | undefined {
  const logs = profileForSurface([...profiles], logsSurfaceKey);
  if (!logs) return undefined;
  const traces = profiles
    .filter((document) => document.render === "traces" && nameOf(document))
    .sort((a, b) => nameOf(a).localeCompare(nameOf(b)));
  const connection = effectiveProfileConnection(logs, profiles);
  return (
    traces.find((document) => connection && effectiveProfileConnection(document, profiles) === connection) ??
    (traces.length === 1 ? traces[0] : undefined)
  );
}

/** The route that opens a trace in a traces profile, over the time around the line that named it. */
export function logTraceRoute(traces: ProfileDocument, traceId: string, timestamp: string): string {
  const query = new URLSearchParams();
  const params = Array.isArray(traces.params) ? (traces.params as { name?: string; role?: string }[]) : [];
  const at = new Date(timestamp).getTime();
  if (timestamp && !Number.isNaN(at)) {
    for (const { name, role } of params) {
      const offset = WINDOW_OFFSETS.get(role ?? "");
      if (name && offset !== undefined) query.set(name, new Date(at + offset).toISOString());
    }
  }
  query.set("trace", traceId);
  return `/profile-${profileSlug(nameOf(traces))}?${query}`;
}
