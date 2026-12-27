// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { ConnectionOtel } from "./connectionOtel";
import { SourceBreadcrumb } from "./sourceBreadcrumb";

// The real portal needs EntityExplorerApp's top bar; a plain <nav> stands in.
vi.mock("@flanksource/clicky-ui", async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  ExplorerNavPortal: ({ parentHref, children }: { parentHref: string; children: ReactNode }) => (
    <nav aria-label="Breadcrumb" data-parent={parentHref}>{children}</nav>
  ),
}));

let root: Root;
let container: HTMLDivElement;
afterEach(async () => { await act(async () => root?.unmount()); container?.remove(); vi.unstubAllGlobals(); vi.restoreAllMocks(); window.history.replaceState(null, "", "/"); });

it("holds the host, the tool and the open trace's title, leading back to the search", async () => {
  window.history.replaceState(null, "", "/sources/search/traces?tab=traces&minSpans=2");
  const summary = { traceId: "0123456789abcdef0123456789abcdef", operation: "POST /orders", service: "checkout", startedAt: "2026-11-02T10:00:00Z", durationMs: 100, spanCount: 2, errors: 0, services: ["checkout"] };
  vi.stubGlobal("fetch", vi.fn((url: string) => Promise.resolve(new Response(JSON.stringify(url.includes(`/traces/${summary.traceId}`) ? {
    summary, spans: [{ traceId: summary.traceId, spanId: "root", operation: summary.operation, service: "checkout", startedAt: summary.startedAt, durationMs: 100, status: "ok" }], missingParents: [],
  } : { traces: [summary], total: 1, services: ["checkout"], attributes: [], rootOperations: [{ operation: summary.operation, count: 1, p50Ms: 100, p95Ms: 100 }] })))));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  // The results list renders the rows its height has room for, and jsdom has no layout.
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(400);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(400);
  // The waterfall scrolls to the selected span through CSS.escape, which jsdom lacks.
  vi.stubGlobal("CSS", { escape: (value: string) => value });
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
  await act(async () => { root.render(
    <QueryClientProvider client={new QueryClient()}>
      <SourceBreadcrumb host="db.acme.test, prod" title="Traces" actions={<button>uat-a</button>}>
        <ConnectionOtel id="search" name="Search" embedded />
      </SourceBreadcrumb>
    </QueryClientProvider>,
  ); });
  const nav = () => container.querySelector<HTMLElement>("nav[aria-label=Breadcrumb]")!;
  const crumbLink = () => Array.from(nav().querySelectorAll("a")).find((link) => link.textContent === "Traces");

  expect({ parent: nav().dataset.parent, text: nav().textContent, link: crumbLink() }).toEqual({ parent: "/sources", text: "db.acme.test, prodTracesOpenuat-a", link: undefined });

  expect(container.querySelectorAll("[aria-label='Trace ID']")).toHaveLength(1);
  expect(nav().querySelector("[aria-label='Trace ID']")).not.toBeNull();

  await vi.waitFor(() => expect(container.querySelector("tbody a")).not.toBeNull());
  await act(async () => { container.querySelector<HTMLAnchorElement>("tbody a")!.click(); });
  await vi.waitFor(() => expect(nav().querySelector("h1")?.textContent).toBe(summary.operation));
  expect(container.textContent).not.toContain("Back to trace search");
  expect(nav().textContent).toContain("uat-a");

  await act(async () => { crumbLink()!.click(); });
  await vi.waitFor(() => expect(crumbLink()).toBeUndefined());
  const after = new URLSearchParams(window.location.search);
  expect({ trace: after.get("trace"), minSpans: after.get("minSpans"), tab: after.get("tab") }).toEqual({ trace: null, minSpans: "2", tab: "traces" });
});
