import type { TimeseriesPoint } from "@flanksource/clicky-ui/data";
import type { Recorded } from "./useRecording";

/** One row of a server_activity capture, with null for what it lacks. */
export type ActivityRow = {
  key: string;
  record: "metrics" | "request";
  sampledAt: string;
  engine: string;
  database?: string | null;
  metrics?: Record<string, number> | null;
  request?: string | null;
  state?: string | null;
  wait?: string | null;
  blockedBy?: string | null;
  user?: string | null;
  application?: string | null;
  client?: string | null;
  startedAt?: string | null;
  elapsedMs?: number | null;
  cpuMs?: number | null;
  memoryBytes?: number | null;
  reads?: number | null;
  statement?: string | null;
};

type MetricPanel = { title: string; unit: string; series: Array<{ metric: string; label: string }> };

const PANELS: readonly MetricPanel[] = [
  { title: "CPU", unit: "percent", series: [{ metric: "cpu.percent", label: "Server" }, { metric: "cpu.other", label: "Other processes" }] },
  { title: "Memory", unit: "percent", series: [{ metric: "memory.percent", label: "Machine" }, { metric: "heap.percent", label: "Heap" }] },
  { title: "Memory used by the server", unit: "bytes", series: [{ metric: "memory.used", label: "Used" }] },
  {
    title: "Requests", unit: "short",
    series: [{ metric: "requests.active", label: "Running" }, { metric: "requests.blocked", label: "Blocked" }, { metric: "search.queue", label: "Queued" }],
  },
  { title: "Work per second", unit: "short", series: [{ metric: "batches", label: "Batches" }, { metric: "transactions", label: "Transactions" }] },
  { title: "Connections", unit: "short", series: [{ metric: "connections", label: "Open" }] },
  { title: "Disk operations per second", unit: "short", series: [{ metric: "io.reads", label: "Reads" }, { metric: "io.writes", label: "Writes" }] },
  { title: "Disk throughput", unit: "binBps", series: [{ metric: "io.readBytes", label: "Read" }, { metric: "io.writeBytes", label: "Written" }] },
  { title: "Disk latency", unit: "ms", series: [{ metric: "io.readLatency", label: "Reads" }, { metric: "io.writeLatency", label: "Writes" }] },
  { title: "Cache hits", unit: "percent", series: [{ metric: "cache.hit", label: "From memory" }] },
  { title: "Rows per second", unit: "short", series: [{ metric: "rows.read", label: "Read" }, { metric: "rows.written", label: "Written" }] },
  { title: "Temporary files", unit: "binBps", series: [{ metric: "temp.bytes", label: "Written" }] },
  { title: "Deadlocks per second", unit: "short", series: [{ metric: "deadlocks", label: "Deadlocks" }] },
  { title: "Shards and tasks", unit: "short", series: [{ metric: "shards.unassigned", label: "Unassigned shards" }, { metric: "tasks.pending", label: "Pending tasks" }] },
  { title: "Rejected searches per second", unit: "short", series: [{ metric: "search.rejected", label: "Rejected" }] },
];

export type PlottedPanel = { title: string; unit: string; series: Array<{ metric: string; label: string; points: TimeseriesPoint[] }> };

/**
 * The panels a server or one of its databases has measurements for, since `from`.
 * A database is stored only at the readings it did something in, so one the
 * server was read at without it was idle then. Nothing is known between captures.
 */
export function plotMetrics(recorded: readonly Recorded<ActivityRow>[], options: { database?: string | undefined; from: number }): PlottedPanel[] {
  const points = new Map<string, TimeseriesPoint[]>();
  const captures = recorded
    .map(({ rows }) => rows.filter((row) => row.record === "metrics" && Date.parse(row.sampledAt) >= options.from))
    .filter((rows) => rows.length > 0)
    .sort((a, b) => a[0]!.sampledAt.localeCompare(b[0]!.sampledAt));
  let previous: string | undefined;
  for (const rows of captures) {
    const server = rows.filter((row) => !row.database).sort((a, b) => a.sampledAt.localeCompare(b.sampledAt));
    if (previous) {
      const at = new Date(Date.parse(previous) + 1).toISOString();
      for (const series of points.values()) series.push({ at, value: null });
    }
    const own = options.database ? rows.filter((row) => row.database === options.database) : [];
    const measured = new Set(own.flatMap((row) => Object.keys(row.metrics ?? {})));
    const at = new Map(own.map((row) => [row.sampledAt, row]));
    for (const row of server) {
      const metrics = options.database
        ? Object.fromEntries([...measured].filter((name) => name in (row.metrics ?? {})).map((name) => [name, at.get(row.sampledAt)?.metrics?.[name] ?? 0]))
        : (row.metrics ?? {});
      for (const [name, value] of Object.entries(metrics)) {
        if (!points.has(name)) points.set(name, []);
        points.get(name)!.push({ at: row.sampledAt, value });
      }
      previous = row.sampledAt;
    }
  }
  return PANELS.map(({ title, unit, series }) => ({
    title, unit, series: series.flatMap(({ metric, label }) => (points.has(metric) ? [{ metric, label, points: points.get(metric)! }] : [])),
  })).filter(({ series }) => series.length > 0);
}

export type SeenRequest = ActivityRow & { running: boolean };

/** The requests seen since `from`, newest first, each as the last reading saw it. */
export function seenRequests(
  recorded: readonly Recorded<ActivityRow>[],
  options: { database?: string | undefined; from: number; live: string | undefined },
): SeenRequest[] {
  const seen = new Map<string, SeenRequest>();
  for (const { recording, rows } of recorded) {
    const latest = rows.reduce((last, row) => (row.record === "metrics" && row.sampledAt > last ? row.sampledAt : last), "");
    for (const row of rows) {
      if (row.record !== "request" || Date.parse(row.sampledAt) < options.from) continue;
      if (options.database && row.database !== options.database) continue;
      const known = seen.get(row.key);
      if (known && known.sampledAt >= row.sampledAt) continue;
      seen.set(row.key, { ...row, running: recording.id === options.live && row.sampledAt >= latest });
    }
  }
  return [...seen.values()].sort((a, b) => (b.startedAt ?? "").localeCompare(a.startedAt ?? ""));
}
