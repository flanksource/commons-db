import type { ClickyColumn, ClickyNode } from "@flanksource/clicky-ui/clicky";

/**
 * The column kind the server puts on the one column of a span profile that
 * holds the trace id (query.ColumnKindTraceID). Which column that is depends on
 * the index behind the profile — `traceID` on Jaeger, `trace_id` elsewhere — so
 * it is read from the result rather than guessed from a name.
 */
export const TRACE_ID_KIND = "trace_id";

export function traceIdColumnName(columns: readonly ClickyColumn[]): string | undefined {
  // The column type lists the kinds the table knows; this one is the host's.
  return columns.find((column) => (column.kind as string | undefined) === TRACE_ID_KIND)?.name;
}

/** The full trace id a cell holds, preferring the raw value over a truncated rendering. */
export function cellTraceId(cell: ClickyNode | undefined): string | undefined {
  const value = typeof cell?.filterValue === "string" ? cell.filterValue : cell?.plain;
  return value?.trim() || undefined;
}

/**
 * The route that shows one trace of the profile at `pathname`, or the listing
 * when no trace is given. The listing's own query (filters, paging, sort) rides
 * along so closing the trace lands on the table the reader left.
 */
export function traceViewHref({
  pathname,
  search,
  trace,
  span,
}: {
  pathname: string;
  search: string;
  trace?: string | undefined;
  span?: string | undefined;
}): string {
  const query = new URLSearchParams(search);
  query.delete("trace");
  query.delete("span");
  if (trace) query.set("trace", trace);
  if (trace && span) query.set("span", span);
  const text = query.toString();
  return text ? `${pathname}?${text}` : pathname;
}
