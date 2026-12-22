import {
  AnsiHtml,
  type DataTableColumn,
  type LogsTableRow,
  type ResultRenderContext,
} from "@flanksource/clicky-ui";
import type { ClickyColumn, ClickyNode } from "@flanksource/clicky-ui/clicky";
import type { MouseEvent, ReactNode } from "react";

/** Where a log line's trace opens, given the trace id and the line's own time. */
export type LogTraceHref = (traceId: string, timestamp: string) => {
  href: string;
  onClick: (event: MouseEvent<HTMLAnchorElement>) => void;
};

export type LogsSorting = {
  sort: { key: string; dir: "asc" | "desc" } | null;
  onSortChange: (sort: { key: string; dir: "asc" | "desc" } | null) => void;
};

// The names the log table normalizes a record onto; a column under any other
// name is read from the record itself.
const CANONICAL: Record<string, Partial<DataTableColumn<LogsTableRow>>> = {
  timestamp: { shrink: true, minWidth: 190, render: (value) => <LogInstant value={value} /> },
  level: { kind: "status", shrink: true, minWidth: 96, status: { showLabel: true } },
  pod: { shrink: true },
  logger: { shrink: true },
  thread: { shrink: true },
  message: { grow: true, minWidth: 360, cellClassName: "font-mono text-xs", render: renderMessage },
};
const TRACE_ID = /^trace[_.-]?id$/i;

/**
 * The profile's columns, in the order and under the labels it declares them. A
 * column that starts hidden stays in the column menu.
 */
export function logsColumns(table: ClickyNode, traceHref?: LogTraceHref): DataTableColumn<LogsTableRow>[] | undefined {
  if (!table.columns?.length) return undefined;
  return table.columns.map((column) => {
    const canonical = CANONICAL[column.name];
    return {
      key: column.name,
      label: column.label || column.name,
      sortable: Boolean(column.sortKey),
      ...(column.defaultHidden ? { defaultHidden: true } : {}),
      ...(canonical ?? {
        accessor: (row: LogsTableRow) => recordValue(row, column.name),
        render: (value: unknown, row: LogsTableRow) => renderValue(column, value, row, traceHref),
        shrink: true,
      }),
    };
  });
}

/** The table's sort bound to the server's, or none when it sorts by a column not shown. */
export function logsSorting(table: ClickyNode, server: NonNullable<ResultRenderContext["sort"]>): LogsSorting {
  const columns = table.columns ?? [];
  const sorted = columns.find((column) => column.sortKey && column.sortKey === server.value?.key);
  return {
    sort: sorted && server.value ? { key: sorted.name, dir: server.value.dir } : null,
    onSortChange: (next) => {
      const key = next && columns.find((column) => column.name === next.key)?.sortKey;
      server.onChange(next && key ? { key, dir: next.dir } : null);
    },
  };
}

function recordValue(row: LogsTableRow, name: string): unknown {
  return row.raw && typeof row.raw === "object" ? (row.raw as Record<string, unknown>)[name] : undefined;
}

function renderValue(column: ClickyColumn, value: unknown, row: LogsTableRow, traceHref?: LogTraceHref): ReactNode {
  if (value === undefined || value === null || value === "") return null;
  if (column.format === "date") return <LogInstant value={value} />;
  const text = typeof value === "object" ? JSON.stringify(value) : String(value);
  if (traceHref && TRACE_ID.test(column.name)) {
    return (
      <a
        {...traceHref(text, row.timestamp)}
        className="font-mono text-xs text-primary underline-offset-2 hover:underline"
        title={`Open trace ${text}`}
      >
        {text.length > 16 ? `${text.slice(0, 12)}…` : text}
      </a>
    );
  }
  return <span className="block max-w-80 truncate" title={text}>{text}</span>;
}

function renderMessage(value: unknown): ReactNode {
  const text = value == null ? "" : String(value);
  return text.includes("\u001b[") ? <AnsiHtml as="span" text={text} className="whitespace-pre-wrap break-words" /> : text;
}

/** An instant in the reader's zone, to the millisecond; the title keeps it in UTC. */
function LogInstant({ value }: { value: unknown }) {
  const text = value == null ? "" : String(value);
  const instant = new Date(text);
  if (!text) return null;
  if (Number.isNaN(instant.getTime())) return <span className="text-destructive" title="Not a recognised timestamp">{text}</span>;
  return (
    <time dateTime={text} title={instant.toISOString()} className="whitespace-nowrap tabular-nums text-muted-foreground">
      {instant.toLocaleString(undefined, {
        month: "short", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit",
        fractionalSecondDigits: 3, hourCycle: "h23",
        ...(instant.getFullYear() === new Date().getFullYear() ? {} : { year: "numeric" }),
      })}
    </time>
  );
}
