import { useEffect, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Button, useRouter } from "@flanksource/clicky-ui";
import { OtelTraceSearch, OtelTraceDetail, useTraceSearch, useTraceLookup, otelSearchParams, readOtelSearchValues, type OtelTrace, type OtelSearchResult, type OtelSearchValues } from "@flanksource/clicky-ui/data";
import { responseError, RequestError } from "./connectionFormats";
import { TraceFormatsOffer } from "./detectedFormats";
import { mountedRoute } from "./mount";
import { useHostedToolActions, useHostedTraceTitle } from "./sourceBreadcrumb";

const SEARCH_DEFAULTS: OtelSearchValues = { lookback: "1h", limit: 100 };

export function ConnectionOtel({ id, name, embedded = false, index }: { id: string; name: string; embedded?: boolean; /** The index searched unless the address names another. */ index?: string }) {
  const { navigate, pathname } = useRouter();
  const hostedActions = useHostedToolActions();
  const client = useQueryClient();
  const params = new URLSearchParams(window.location.search);
  const trace = params.get("trace");
  for (const key of ["tab", "trace", "span"]) params.delete(key);
  const [value, setValue] = useState<OtelSearchValues>(() => ({ ...SEARCH_DEFAULTS, index, ...readOtelSearchValues(params), source: id }));
  useEffect(() => {
    const restore = () => {
      const params = new URLSearchParams(window.location.search);
      for (const key of ["tab", "trace", "span"]) params.delete(key);
      setValue({ ...SEARCH_DEFAULTS, index, ...readOtelSearchValues(params), source: id });
    };
    window.addEventListener("popstate", restore);
    return () => window.removeEventListener("popstate", restore);
  }, [id, index]);
  // What is on screen now, for a save that finishes after the reader moved on.
  const shown = useRef<{ value: OtelSearchValues; trace: string | null } | null>(null);
  useEffect(() => {
    shown.current = { value, trace };
    return () => { shown.current = null; };
  }, [value, trace]);
  const base = mountedRoute(`/api/v1/connection/${encodeURIComponent(id)}/browser/traces`);
  const search = useTraceSearch({ queryKey: ["connection-traces", id, value], baseUrl: base, value, enabled: !trace, read: read<OtelSearchResult> });
  const lookup = useTraceLookup(base, value);
  const href = (trace?: string, span?: string) => {
    const query = otelSearchParams(value); query.set("tab", "traces");
    if (trace) query.set("trace", trace);
    if (span) query.set("span", span);
    return `${pathname}?${query}`;
  };
  if (trace) return <TraceDetail id={id} value={value} trace={trace} base={base} href={href} />;
  const show = (next: OtelSearchValues) => {
    setValue(next);
    const query = otelSearchParams(next); query.set("tab", "traces"); navigate(`${pathname}?${query}`, { replace: true });
  };
  const change = (next: Partial<OtelSearchValues>) => show({ ...value, ...next, source: id });
  const applySavedIndex = () => {
    const now = shown.current;
    if (!now || now.trace || now.value.index !== value.index || now.value.format !== value.format) return;
    // The connection now names the index, so the address must not override it.
    show({ ...now.value, index: undefined, format: undefined, offset: undefined, asOf: undefined });
    void client.invalidateQueries({ queryKey: ["connection-traces", id] });
  };
  // A missing index is answered with what the cluster does have, not with the error.
  const missingIndex = searchedMissingIndex(search.error);
  return <OtelTraceSearch value={value} sources={[{ id, name, type: "opensearch" }]} allowRecords={false} lookup={lookup} embedded={embedded} exportUrl={(format, values) => `${base}?${otelSearchParams(values)}&__export=${format}`} {...(hostedActions ? { renderJump: hostedActions } : {})} {...(search.data && !missingIndex ? { result: search.data } : {})} loading={search.isFetching} continuation={search.continuation} scroll={search.scroll} {...(search.error && !missingIndex ? { error: search.error.message } : {})} onChange={change} onOpen={trace => navigate(href(trace))} href={href} onCancel={() => void client.cancelQueries({ queryKey: ["connection-traces", id] })} onRetry={search.refresh}
    // Keyed by the search it answers, so a running save keeps the index and format it started from.
    {...(missingIndex ? { instead: <TraceFormatsOffer key={`${value.index}|${value.format}`} id={id} index={missingIndex}
      onUseNow={format => change({ ...format.properties, offset: undefined, asOf: undefined })}
      onSaved={applySavedIndex} /> } : {})} />;
}

/** The index a search failed to find, as the server resolved it. */
function searchedMissingIndex(error: Error | null): string | undefined {
  if (!(error instanceof RequestError) || error.code !== "trace_index_not_found") return undefined;
  const index = error.context?.index;
  return typeof index === "string" ? index : undefined;
}

const read = async <T,>(url: string, signal: AbortSignal): Promise<T> => {
  const response = await fetch(url, { signal });
  if (!response.ok) throw await responseError(response);
  return response.json() as Promise<T>;
};

function TraceDetail({ id, value, trace, base, href }: {
  id: string;
  value: OtelSearchValues;
  trace: string;
  base: string;
  href: (trace?: string, span?: string) => string;
}) {
  const { navigate } = useRouter();
  const hostedTitle = useHostedTraceTitle();
  const detail = useQuery({ queryKey: ["connection-trace", id, value.index, value.format, trace], queryFn: ({ signal }) => read<OtelTrace>(`${base}/${encodeURIComponent(trace)}?${otelSearchParams({ index: value.index, format: value.format })}`, signal), retry: false });
  // The trace alone: the search it was opened from ages out of its window.
  const stored = otelSearchParams({ index: value.index, format: value.format });
  const permalink = () => {
    const query = new URLSearchParams(stored); query.set("tab", "traces"); query.set("trace", trace);
    return `${window.location.origin}${window.location.pathname}?${query}`;
  };
  const exportUrl = (format: string) => `${base}/${encodeURIComponent(trace)}?${new URLSearchParams([...stored, ["__export", format]])}`;
  return <div className="min-w-0 space-y-3">
    {!hostedTitle && <Button variant="link" onClick={() => navigate(href())}>Back to trace search</Button>}
    {detail.isPending && <p role="status">Loading trace…</p>}
    {detail.error && <p role="alert">{detail.error.message}</p>}
    {detail.data && <OtelTraceDetail trace={detail.data} permalink={permalink} exportUrl={exportUrl} {...(new URLSearchParams(window.location.search).get("span") ? { selectedSpanId: new URLSearchParams(window.location.search).get("span")! } : {})} onSelectSpan={span => navigate(href(trace, span), { replace: true })} {...(hostedTitle ? { renderTitle: hostedTitle } : {})} />}
  </div>;
}
