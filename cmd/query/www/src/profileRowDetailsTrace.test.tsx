// @vitest-environment jsdom
import { act, type ComponentProps, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { OtelTraceTable } from "@flanksource/clicky-ui/data";
import type { OperationsApiClient, ResultRenderContext } from "@flanksource/clicky-ui";
import { afterEach, describe, expect, it, vi } from "vitest";
import { profileRowDetailsResult } from "./profileRowDetails";

const observed = vi.hoisted(() => ({
  props: undefined as ComponentProps<typeof OtelTraceTable> | undefined,
}));
vi.mock("@flanksource/clicky-ui/data", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@flanksource/clicky-ui/data")>()),
  OtelTraceTable: (props: ComponentProps<typeof OtelTraceTable>) => {
    observed.props = props;
    return <p>trace view</p>;
  },
}));

const trace = "2963f555bcc337250b75f16f9e9261dd";
let root: Root;
let container: HTMLDivElement;
afterEach(async () => {
  await act(async () => root?.unmount());
  container?.remove();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
  observed.props = undefined;
});

function listing(traceColumn: Record<string, unknown>) {
  return {
    response: {
      requestUrl: "/api/v1/profile/profile-otel?limit=50&filter.serviceName=%21jaeger",
      responseHeaders: { "x-max-page-size": "1000" },
      contentType: "application/json+clicky",
      parsed: {
        node: {
          kind: "table",
          columns: [{ name: "operationName", label: "Operation" }, { name: "traceID", hidden: true, ...traceColumn }],
          rows: [
            {
              cells: {
                operationName: { kind: "text", plain: "GET /health", text: "GET /health" },
                traceID: { kind: "text", plain: trace, text: trace },
              },
            },
          ],
        },
      },
    },
    surfaceKey: "profile-otel",
    loading: false,
    defaultView: null,
  } as unknown as ResultRenderContext;
}

async function mount(search: string, context: ResultRenderContext) {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ kind: "table", rows: [] }))));
  window.history.replaceState(null, "", `/profile-otel${search}`);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  const client = new QueryClient();
  const node: ReactNode = profileRowDetailsResult(context, {} as OperationsApiClient, "profile-otel", []);
  await act(async () => root.render(<QueryClientProvider client={client}>{node}</QueryClientProvider>));
  await act(async () => new Promise((resolve) => setTimeout(resolve, 0)));
}

const openDetails = () => act(async () => [...container.querySelectorAll("td")].find((cell) => cell.textContent === "GET /health")!.click());
const detailsLink = () => document.body.querySelector<HTMLAnchorElement>('[role="dialog"] a');

describe("trace link on a span profile's table", () => {
  it("shows the trace id in the row details as a link to this profile's trace view, keeping the filters", async () => {
    await mount("?filter.serviceName=%21jaeger&offset=0", listing({ kind: "trace_id" }));
    await openDetails();

    expect(detailsLink()?.textContent).toBe(trace);
    expect(detailsLink()?.getAttribute("href")).toBe(`/profile-otel?filter.serviceName=%21jaeger&offset=0&trace=${trace}`);
  });

  it("opens the trace in place when the link is clicked, without a page load", async () => {
    await mount("?filter.serviceName=%21jaeger", listing({ kind: "trace_id" }));
    await openDetails();
    const event = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 });
    await act(async () => detailsLink()!.dispatchEvent(event));

    expect(event.defaultPrevented).toBe(true);
    expect(window.location.pathname + window.location.search).toBe(`/profile-otel?filter.serviceName=%21jaeger&trace=${trace}`);
  });

  it("links the trace id in the table cell too when the column is shown, without opening the row", async () => {
    await mount("?filter.serviceName=%21jaeger", listing({ kind: "trace_id", hidden: false }));
    const link = [...container.querySelectorAll("a")].find((anchor) => anchor.textContent === trace);

    expect(link?.getAttribute("href")).toBe(`/profile-otel?filter.serviceName=%21jaeger&trace=${trace}`);
    await act(async () => link!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 })));
    expect(window.location.search).toBe(`?filter.serviceName=%21jaeger&trace=${trace}`);
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
  });

  it("mounts the trace view instead of the table when the URL names a trace", async () => {
    await mount(`?filter.serviceName=%21jaeger&trace=${trace}`, listing({ kind: "trace_id" }));

    expect(container.textContent).toBe("trace view");
    expect(observed.props?.selectedTraceId).toBe(trace);
  });

  it("has no link, and ignores ?trace=, when the server marked no trace id column", async () => {
    await mount(`?trace=${trace}`, listing({}));
    expect(observed.props).toBeUndefined();
    await openDetails();

    expect(container.textContent).toContain("GET /health");
    expect(detailsLink()).toBeNull();
    expect(document.body.querySelector('[role="dialog"]')?.textContent).toContain(trace);
  });
});
