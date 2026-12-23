// @vitest-environment jsdom
import { LogsTable, normalizeLogsTableRows } from "@flanksource/clicky-ui";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import { logsColumns, logsSorting } from "./logsColumns";
import { clickyLogsRows } from "./logsProfiles";

const instant = "2026-12-22T18:26:27.689Z";
const text = (value: string, filterValue: unknown = value) => ({ kind: "text", text: value, plain: value, filterValue });
const table = {
  kind: "table",
  columns: [
    { name: "level", label: "Severity", sortKey: "level" },
    { name: "timestamp", label: "Time", sortKey: "timestamp" },
    { name: "trace_id", label: "Trace" },
    { name: "message", label: "Message" },
  ],
  rows: [{ cells: {
    level: text("ERROR"), timestamp: text("2026-12-22 18:26:27", instant), trace_id: text("abc"), message: text("pool timed out"),
  } }],
} as never;

describe("a logs profile's columns", () => {
  it("keep the profile's order and labels, and read what the log table does not know from the record", () => {
    const columns = logsColumns(table, (id) => ({ href: `/trace/${id}`, onClick: () => {} }))!;
    expect(columns.map(({ key, label, sortable }) => ({ key, label, sortable }))).toEqual([
      { key: "level", label: "Severity", sortable: true },
      { key: "timestamp", label: "Time", sortable: true },
      { key: "trace_id", label: "Trace", sortable: false },
      { key: "message", label: "Message", sortable: false },
    ]);
    const markup = renderToStaticMarkup(<LogsTable logs={clickyLogsRows(table)!} columns={columns} />);
    expect(markup).toContain('href="/trace/abc"');
    expect(markup).not.toContain("Tags");
  });

  it("keep an instant's zone and milliseconds", () => {
    const rows = clickyLogsRows(table)!;
    expect(rows[0]!.timestamp).toBe(instant);
    const [row] = normalizeLogsTableRows(rows);
    const time = logsColumns(table)!.find((column) => column.key === "timestamp")!;
    expect(renderToStaticMarkup(<>{time.render!(row!.timestamp, row!)}</>)).toContain(".689");
  });
});

describe("sorting logs", () => {
  it("asks the server, and marks only a sort the server applied", () => {
    const onChange = vi.fn();
    const sorting = logsSorting(table, { value: { key: "timestamp", dir: "desc" }, onChange });
    expect(sorting.sort).toEqual({ key: "timestamp", dir: "desc" });
    sorting.onSortChange({ key: "level", dir: "asc" });
    expect(onChange).toHaveBeenCalledWith({ key: "level", dir: "asc" });
    expect(logsSorting(table, { value: { key: "hidden", dir: "asc" }, onChange }).sort).toBeNull();
  });
});
