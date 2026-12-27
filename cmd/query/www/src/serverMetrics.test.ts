import { describe, expect, it } from "vitest";
import { plotMetrics, seenRequests, type ActivityRow } from "./serverMetrics";
import type { Recorded } from "./useRecording";

const at = (minute: number) => `2026-12-01T10:0${minute}:00Z`;
const measured = (minute: number, metrics: Record<string, number>, database?: string): ActivityRow => ({
  key: `metrics/${database ?? ""}/${minute}`, record: "metrics", engine: "postgres", sampledAt: at(minute), metrics, ...(database ? { database } : {}),
});
const request = (key: string, minute: number, more: Partial<ActivityRow> = {}): ActivityRow => ({
  key, record: "request", engine: "postgres", sampledAt: at(minute), startedAt: at(0), ...more,
});
const capture = (id: string, rows: ActivityRow[]): Recorded<ActivityRow> => ({ recording: { id, state: "running", startedAt: at(0) }, rows });
const values = (panels: ReturnType<typeof plotMetrics>, title: string) => panels.find((panel) => panel.title === title)?.series[0]?.points.map(({ value }) => value);

describe("plotting what was measured", () => {
  it("shows only what was measured and breaks the line between captures", () => {
    const panels = plotMetrics([capture("b", [measured(5, { connections: 7 })]), capture("a", [measured(1, { connections: 3 }), measured(0, { connections: 1 })])], { from: 0 });
    expect(panels.map(({ title }) => title)).toEqual(["Connections"]);
    expect(values(panels, "Connections")).toEqual([1, 3, null, 7]);
  });

  it("reads a database with no row at a reading as idle then", () => {
    const rows = [0, 1, 2].map((minute) => measured(minute, { transactions: 9, "connections.percent": 5 }));
    const panels = plotMetrics([capture("a", [...rows, measured(1, { transactions: 4 }, "orders"), measured(1, { transactions: 5 }, "users")])], { from: 0, database: "orders" });
    expect(values(panels, "Work per second")).toEqual([0, 4, 0]);
    expect(panels).toHaveLength(1);
  });

  it("leaves out what is older than the window", () => {
    expect(plotMetrics([capture("a", [measured(0, { connections: 1 }), measured(3, { connections: 2 })])], { from: Date.parse(at(2)) })[0]!.series[0]!.points).toHaveLength(1);
  });
});

describe("requests seen", () => {
  it("lists each once, as last seen, and running only while the latest reading saw it", () => {
    const seen = seenRequests([
      capture("live", [measured(2, {}), request("a", 2, { database: "orders" }), request("b", 1, { database: "users" })]),
      capture("old", [request("a", 1, { state: "earlier" })]),
    ], { from: 0, live: "live" });
    expect(seen.map(({ key, running, state }) => [key, running, state])).toEqual([["a", true, undefined], ["b", false, undefined]]);
    expect(seenRequests([capture("live", [request("a", 2, { database: "orders" })])], { from: 0, live: undefined, database: "users" })).toEqual([]);
  });
});
