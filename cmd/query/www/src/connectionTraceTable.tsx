import { Button } from "@flanksource/clicky-ui";
import { useState } from "react";
import { TracePlan } from "./connectionTracePlan";
import { formatDuration } from "@flanksource/clicky-ui/utils";
import { statementOf, type TraceRow } from "./connectionTraceApi";

const HEADINGS = [
  "Time",
  "Event",
  "Statement",
  "Duration",
  "CPU",
  "Reads",
  "Writes",
  "Rows",
  "Database",
  "User",
  "Application",
  "Actions",
];

const milliseconds = (value: number) => formatDuration(value, { from: "ms" });

function TraceRowCells({ row, onPlan, onEditor }: { row: TraceRow; onPlan: () => void; onEditor: () => void }) {
  const statement = statementOf(row);
  return (
    <>
      <td className="whitespace-nowrap px-3 py-2">{row.timestamp ?? "—"}</td>
      <td className="px-3 py-2">
        {row.name || "—"}
      </td>
      <td className="max-w-xl whitespace-pre-wrap px-3 py-2 font-mono">
        {row.errorMessage || statement || "—"}
      </td>
      <td className="whitespace-nowrap px-3 py-2">
        {milliseconds(row.durationMs)}
      </td>
      <td className="whitespace-nowrap px-3 py-2">
        {milliseconds(row.cpuMs)}
      </td>
      <td className="px-3 py-2">{row.logicalReads}</td>
      <td className="px-3 py-2">{row.writes}</td>
      <td className="px-3 py-2">{row.rowCount}</td>
      <td className="px-3 py-2">{row.database || "—"}</td>
      <td className="px-3 py-2">{row.username || "—"}</td>
      <td className="px-3 py-2">{row.clientApp || "—"}</td>
      <td className="px-3 py-2">
        {statement ? (
          <div className="flex gap-1">
            <Button size="sm" variant="ghost" onClick={onEditor}>
              Open in editor
            </Button>
            {row.errorMessage ? null : (
              <Button size="sm" variant="ghost" onClick={onPlan}>
                Show plan
              </Button>
            )}
          </div>
        ) : null}
      </td>
    </>
  );
}

export function TraceTable({
  id,
  rows,
  empty,
  onEditor,
}: {
  id: string;
  rows: TraceRow[];
  /** What the table says without rows. */
  empty: string;
  onEditor: (query: string, database: string) => void;
}) {
  const [planned, setPlanned] = useState<TraceRow>();
  return (
    <div className="min-h-0 flex-1 overflow-auto rounded-md border">
      <table className="w-full min-w-[1100px] text-left text-xs">
        <thead className="sticky top-0 bg-muted">
          <tr>
            {HEADINGS.map((heading) => (
              <th key={heading} className="px-3 py-2 font-medium">
                {heading}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.length ? (
            rows.map((row) => (
              <tr
                key={row.key}
                className={`border-t align-top ${row.errorMessage ? "bg-amber-500/10" : ""}`}
              >
                <TraceRowCells row={row} onPlan={() => setPlanned(row)} onEditor={() => onEditor(statementOf(row), row.database)} />
              </tr>
            ))
          ) : (
            <tr>
              <td
                colSpan={HEADINGS.length}
                className="px-3 py-12 text-center text-muted-foreground"
              >
                {empty}
              </td>
            </tr>
          )}
        </tbody>
      </table>
      {planned ? <TracePlan id={id} row={planned} onClose={() => setPlanned(undefined)} /> : null}
    </div>
  );
}
