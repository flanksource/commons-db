// @vitest-environment jsdom
import { act, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { OtelTraceTable } from "@flanksource/clicky-ui/data";
import type { ResultRenderContext } from "@flanksource/clicky-ui";
import { afterEach, expect, it, vi } from "vitest";
import { ProfileTraceView } from "./profileTraceView";

const observed = vi.hoisted(() => ({
  props: undefined as ComponentProps<typeof OtelTraceTable> | undefined,
}));
vi.mock("@flanksource/clicky-ui/data", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@flanksource/clicky-ui/data")>()),
  OtelTraceTable: (props: ComponentProps<typeof OtelTraceTable>) => {
    observed.props = props;
    return (
      <div>
        <button onClick={() => props.onSelectSpan("child")}>Select span</button>
        <button onClick={() => props.onSelectTrace()}>Close</button>
      </div>
    );
  },
}));

const trace = "2963f555bcc337250b75f16f9e9261dd";
const listingUrl =
  "/api/v1/profile/profile-otel?limit=50&offset=0&filter.serviceName=%21jaeger&filter.scope=com.oipa.telemetry";

let root: Root;
let container: HTMLDivElement;
let queryClient: QueryClient;
afterEach(async () => {
  await act(async () => root?.unmount());
  queryClient?.clear();
  container?.remove();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
  observed.props = undefined;
});

const spanPage = (spanId: string) => ({
  kind: "table",
  columns: [{ name: "traceID", kind: "trace_id" }],
  rows: [
    {
      cells: {
        _trace: {
          kind: "code",
          language: "json",
          source: JSON.stringify({
            traceId: trace,
            spanId,
            startedAt: "2026-11-02T10:00:00Z",
            service: "checkout",
            operation: "POST /orders",
            status: "unset",
            durationMs: 0.25,
          }),
        },
      },
    },
  ],
});

async function mountTraceView(search: string) {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  window.history.replaceState(null, "", `/profile-otel${search}`);
  const requested: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string) => {
      requested.push(url);
      return new Response(JSON.stringify(spanPage("root")), { status: 200 });
    }),
  );
  const context = {
    surfaceKey: "profile-otel",
    response: { requestUrl: listingUrl, responseHeaders: { "x-max-page-size": "1000" }, parsed: { node: spanPage("listing") } },
    loading: false,
    defaultView: "table",
    filterConfig: { search: { value: "", onChange: vi.fn() } },
  } as unknown as ResultRenderContext;
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  queryClient = new QueryClient();
  await act(async () =>
    root.render(
      <QueryClientProvider client={queryClient}>
        <ProfileTraceView context={context} menuActions={[]} trace={trace} />
      </QueryClientProvider>,
    ),
  );
  await act(async () => new Promise((resolve) => setTimeout(resolve, 0)));
  return { context, requested };
}

it("opens the trace named in the URL from the profile's own endpoint, without the listing's rows", async () => {
  const { context, requested } = await mountTraceView(`?filter.serviceName=%21jaeger&trace=${trace}`);

  expect(observed.props?.selectedTraceId).toBe(trace);
  expect(observed.props?.spans).toEqual([]);
  expect(observed.props?.listing).toBeUndefined();
  expect(observed.props?.externalSearch).toBe(context.filterConfig?.search);
  expect(observed.props?.openTrace?.spans.map((span) => span.spanId)).toEqual(["root"]);
  const scoped = requested.map((url) => new URL(url, "http://host").searchParams);
  expect(scoped.map((query) => query.get("filter.trace_id"))).toEqual([trace, trace]);
  expect(scoped.map((query) => query.has("trace"))).toEqual([false, false]);
});

it("links to the trace and span it shows, keeping the listing's filters", async () => {
  await mountTraceView(`?filter.serviceName=%21jaeger&offset=0&trace=${trace}`);

  expect(observed.props?.traceHref(trace)).toBe(`/profile-otel?filter.serviceName=%21jaeger&offset=0&trace=${trace}`);
  await act(async () => container.querySelectorAll("button")[0]!.click());
  expect(new URLSearchParams(window.location.search).get("span")).toBe("child");
  expect(new URLSearchParams(window.location.search).get("trace")).toBe(trace);
});

it("closes back to the table with the filters intact", async () => {
  await mountTraceView(`?filter.serviceName=%21jaeger&offset=0&trace=${trace}&span=root`);

  await act(async () => container.querySelectorAll("button")[1]!.click());
  expect(window.location.pathname + window.location.search).toBe("/profile-otel?filter.serviceName=%21jaeger&offset=0");
});
