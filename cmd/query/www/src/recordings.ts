import { mountPath } from "./mount";

/** A capture kind the server samples a data source with. */
export type RecordingKind = "server_activity" | "kubernetes_events";

export type Recording = {
  id: string;
  state: string;
  startedAt: string;
  stopAt?: string;
  params?: { connection?: string; namespace?: string };
  error?: string;
  summary?: { source?: { report?: { problem?: string; unavailable?: string[] } } };
};

/** What a capture is started with: the connection, and the one namespace read. */
export type RecordingTarget = { kind: RecordingKind; connectionId: string; namespace?: string | undefined };

export type RecordedEvent<Row> = { sequence: number; row: Row };

/** Rows read so far, by key, and where the next read goes on from. */
export type RecordedRows<Row> = { after: number; rows: ReadonlyMap<string, Row> };

const sessions = `${mountPath}/api/v1/sessions`;
const ENDED = new Set(["completed", "stopped", "interrupted", "failed"]);

export const isRunning = ({ state }: Recording) => !ENDED.has(state);

/** Whether a view can join the capture: one being stopped, as by a reload, cannot be. */
export const joinable = (recording: Recording) => isRunning(recording) && recording.state !== "stopping";

/** Whether the capture reads everything the target asks for. */
export const covers = (recording: Recording, { namespace }: RecordingTarget) =>
  !recording.params?.namespace || recording.params.namespace === namespace;

async function check(response: Response): Promise<Response> {
  if (!response.ok) throw new Error((await response.text()).trim() || `request failed: ${response.status}`);
  return response;
}

/** The captures of a data source that started within the last `minutes`, newest first. */
export async function listRecordings({ kind, connectionId }: RecordingTarget, minutes: number, signal?: AbortSignal): Promise<Recording[]> {
  const params = new URLSearchParams({
    profile: `traces/${kind}`, "label.connection": connectionId, from: `now-${minutes}m`, limit: "200",
  });
  const response = await check(await fetch(`${sessions}?${params}`, { ...(signal ? { signal } : {}) }));
  return ((await response.json()) as { items: Recording[] | null }).items ?? [];
}

export async function startRecording({ kind, connectionId, namespace }: RecordingTarget): Promise<Recording> {
  const response = await check(
    await fetch(`${mountPath}/api/v1/traces/${kind}/sessions`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        params: { connection: connectionId, ...(namespace ? { namespace } : {}) },
        labels: { connection: connectionId },
      }),
    }),
  );
  return response.json() as Promise<Recording>;
}

export async function stopRecording(id: string): Promise<void> {
  await check(await fetch(`${sessions}/${encodeURIComponent(id)}/stop`, { method: "POST" }));
}

/** Adds what a capture stored since `held` was read. A row stored again replaces its earlier copy. */
export async function readRecording<Row>(
  id: string,
  held: RecordedRows<Row> | undefined,
  signal: AbortSignal,
  keyOf: (event: RecordedEvent<Row>) => string,
): Promise<RecordedRows<Row>> {
  const before = held ?? { after: 0, rows: new Map<string, Row>() };
  const response = await fetch(`${sessions}/${encodeURIComponent(id)}/events?format=ndjson`, {
    signal, headers: { "Last-Event-ID": String(before.after) },
  });
  // One that stored nothing, or whose rows have since expired, has none to show.
  if (response.status === 404 || response.status === 410) return before;
  const lines = (await (await check(response)).text()).split("\n").filter(Boolean);
  if (lines.length === 0) return before;
  const rows = new Map(before.rows);
  let after = before.after;
  for (const line of lines) {
    const event = JSON.parse(line) as RecordedEvent<Row>;
    rows.set(keyOf(event), event.row);
    after = Math.max(after, event.sequence);
  }
  return { after, rows };
}

const LEAVE_GRACE_MS = 3_000;
const holds = new Map<string, { count: number; leaving?: ReturnType<typeof setTimeout> }>();
const kept = new Set<string>();

/** Leaves a capture running once the page that started it is left. */
export function keepRecording(id: string, keep: boolean) {
  if (keep) kept.add(id);
  else kept.delete(id);
}

// A request the page is not there to finish: closing or reloading the tab.
if (typeof window !== "undefined")
  window.addEventListener("pagehide", () => {
    for (const id of holds.keys()) if (!kept.has(id)) navigator.sendBeacon(`${sessions}/${encodeURIComponent(id)}/stop`);
  });

/**
 * Keeps a capture this page started going while any view shows it, and stops it
 * once none has for a moment: moving from Metrics to History is not leaving.
 */
export function holdRecording(id: string, onStop: () => void): () => void {
  const hold = holds.get(id) ?? { count: 0 };
  clearTimeout(hold.leaving);
  hold.count++;
  holds.set(id, hold);
  return () => {
    if (--hold.count > 0) return;
    if (kept.has(id)) {
      holds.delete(id);
      return;
    }
    hold.leaving = setTimeout(() => {
      holds.delete(id);
      onStop();
      void stopRecording(id).catch(() => undefined);
    }, LEAVE_GRACE_MS);
  };
}
