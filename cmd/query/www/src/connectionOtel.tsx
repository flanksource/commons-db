import { useEffect, useState } from "react";
import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query";
import { Button, useRouter } from "@flanksource/clicky-ui";
import { OtelTraceSearch, OtelTraceDetail, otelSearchParams, readOtelSearchValues, type OtelTrace, type OtelSearchResult, type OtelSearchValues } from "@flanksource/clicky-ui/data";
import { responseError, RequestError } from "./connectionFormats";
import { TraceFormatsOffer } from "./detectedFormats";
import { mountedRoute } from "./mount";

const SEARCH_DEFAULTS: OtelSearchValues = { lookback: "1h", limit: 100 };

export function ConnectionOtel({ id, name }: { id: string; name: string }) {
  const { navigate, pathname } = useRouter();
  const client = useQueryClient();
  const params = new URLSearchParams(window.location.search);
  const trace = params.get("trace");
  for (const key of ["tab", "trace", "span"]) params.delete(key);
  const [value, setValue] = useState<OtelSearchValues>(() => ({ ...SEARCH_DEFAULTS, ...readOtelSearchValues(params), source: id }));
  useEffect(() => {
    const restore = () => {
      const params = new URLSearchParams(window.location.search);
      for (const key of ["tab", "trace", "span"]) params.delete(key);
      setValue({ ...SEARCH_DEFAULTS, ...readOtelSearchValues(params), source: id });
    };
    window.addEventListener("popstate", restore);
    return () => window.removeEventListener("popstate", restore);
  }, [id]);
  const base = mountedRoute(`/api/v1/connection/${encodeURIComponent(id)}/browser/traces`);
  const read = async <T,>(url: string, signal: AbortSignal): Promise<T> => {
    const response = await fetch(url, { signal });
    if (!response.ok) throw await responseError(response);
    return response.json() as Promise<T>;
  };
  const search = useQuery({ queryKey: ["connection-traces", id, value], queryFn: ({ signal }) => read<OtelSearchResult>(`${base}?${otelSearchParams(value)}`, signal), enabled: !trace, placeholderData: keepPreviousData, retry: false });
  const detail = useQuery({ queryKey: ["connection-trace", id, value.index, value.format, trace], queryFn: ({ signal }) => read<OtelTrace>(`${base}/${encodeURIComponent(trace!)}?${otelSearchParams({ index: value.index, format: value.format })}`, signal), enabled: !!trace, retry: false });
  const href = (trace?: string, span?: string) => {
    const query = otelSearchParams(value); query.set("tab", "traces");
    if (trace) query.set("trace", trace);
    if (span) query.set("span", span);
    return `${pathname}?${query}`;
  };
  if (trace) return <div className="min-w-0 space-y-3">
    <Button variant="link" onClick={() => navigate(href())}>Back to trace search</Button>
    {detail.isPending && <p role="status">Loading trace…</p>}
    {detail.error && <p role="alert">{detail.error.message}</p>}
    {detail.data && <OtelTraceDetail trace={detail.data} {...(new URLSearchParams(window.location.search).get("span") ? { selectedSpanId: new URLSearchParams(window.location.search).get("span")! } : {})} onSelectSpan={span => navigate(href(trace, span), { replace: true })} />}
  </div>;
  const change = (next: Partial<OtelSearchValues>) => {
    const merged = { ...value, ...next, source: id }; setValue(merged);
    const query = otelSearchParams(merged); query.set("tab", "traces"); navigate(`${pathname}?${query}`, { replace: true });
  };
  // A missing index is answered with what the cluster does have, not with the error.
  const indexMissing = search.error instanceof RequestError && search.error.code === "trace_index_not_found";
  return <div className="flex min-h-0 min-w-0 flex-1 flex-col gap-3">
    <OtelTraceSearch value={value} sources={[{ id, name, type: "opensearch" }]} allowRecords={false} {...(search.data ? { result: search.data } : {})} loading={search.isFetching} {...(search.error && !indexMissing ? { error: search.error.message } : {})} onChange={change} onOpen={trace => navigate(href(trace))} href={href} onCancel={() => void client.cancelQueries({ queryKey: ["connection-traces", id] })} onRetry={() => void search.refetch()} />
    {indexMissing && <TraceFormatsOffer id={id} index={value.index}
      onUseNow={format => change({ ...format.properties, offset: undefined })}
      onSaved={() => {
        // The connection now names the index, so the address must not override it.
        change({ index: undefined, format: undefined, offset: undefined });
        void client.invalidateQueries({ queryKey: ["connection-traces", id] });
      }} />}
  </div>;
}
