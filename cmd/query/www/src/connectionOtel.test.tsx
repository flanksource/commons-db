// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ConnectionOtel } from "./connectionOtel";
import { dataPrepper, jaeger, kubernetesLogs, oldJaeger, unreadable } from "./connectionFormats.fixtures";

let root: Root;
let container: HTMLDivElement;
afterEach(async () => { await act(async () => root?.unmount()); container?.remove(); vi.unstubAllGlobals(); vi.restoreAllMocks(); window.history.replaceState(null, "", "/"); });
it("keeps the connection and filters when opening a trace and restoring search", async () => {
  // The virtualized DataTable needs a nonzero viewport in jsdom.
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(400);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(400);
  window.history.replaceState(null, "", "/connection/search?tab=traces&index=example-*&minSpans=2");
  const summary = { traceId: "0123456789abcdef0123456789abcdef", operation: "POST /orders", service: "checkout", startedAt: "2026-11-02T10:00:00Z", durationMs: 100, spanCount: 2, errors: 0, services: ["checkout"] };
  const fetchMock = vi.fn((url: string) => Promise.resolve(new Response(JSON.stringify(url.includes(`/traces/${summary.traceId}`) ? {
    summary, spans: [{ traceId: summary.traceId, spanId: "root", operation: summary.operation, service: "checkout", startedAt: summary.startedAt, durationMs: 100, status: "ok" }], missingParents: [],
  } : { traces: [summary], total: 1, services: ["checkout"], attributes: [], rootOperations: [{ operation: summary.operation, count: 1, p50Ms: 100, p95Ms: 100 }] }))));
  vi.stubGlobal("fetch", fetchMock);
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
  await act(async () => { root.render(<QueryClientProvider client={new QueryClient()}><ConnectionOtel id="search" name="Search" /></QueryClientProvider>); });
  await vi.waitFor(() => expect(container.querySelector("tbody a")).not.toBeNull());
  const push = vi.spyOn(window.history, "pushState");
  await act(async () => { container.querySelector<HTMLAnchorElement>("tbody a")!.click(); });
  expect(push).toHaveBeenCalledTimes(1);
  await vi.waitFor(() => expect(container.textContent).toContain("Back to trace search"));
  expect(new URLSearchParams(window.location.search).get("index")).toBe("example-*");
  expect(new URLSearchParams(window.location.search).get("trace")).toBe(summary.traceId);
  expect(new URLSearchParams(window.location.search).get("tab")).toBe("traces");
  await act(async () => { Array.from(container.querySelectorAll("button")).find(button => button.textContent === "Back to trace search")!.click(); });
  await vi.waitFor(() => expect(container.querySelector("h2")?.textContent).toBe("Traces"));
  expect(new URLSearchParams(window.location.search).get("minSpans")).toBe("2");
});

it("searches every trace when the address sets no span-count floor", async () => {
  window.history.replaceState(null, "", "/connection/search?tab=traces&lookback=1h&limit=100");
  const fetchMock = vi.fn((_url: string) => Promise.resolve(new Response(JSON.stringify({ traces: [], total: 0, services: [], attributes: [], rootOperations: [] }))));
  vi.stubGlobal("fetch", fetchMock);
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
  await act(async () => { root.render(<QueryClientProvider client={new QueryClient()}><ConnectionOtel id="search" name="Search" /></QueryClientProvider>); });
  await vi.waitFor(() => expect(fetchMock).toHaveBeenCalled());
  const search = new URL(fetchMock.mock.calls[0]![0], window.location.origin).searchParams;
  expect({ minSpans: search.get("minSpans"), lookback: search.get("lookback"), limit: search.get("limit") }).toEqual({ minSpans: null, lookback: "1h", limit: "100" });
});

describe("when the searched trace index does not exist", () => {
  const missing = (index: string) => ({ code: "trace_index_not_found", message: `no OpenSearch index matches "${index}"`, context: { index } });
  const empty = { traces: [], total: 0, services: [], attributes: [], rootOperations: [] };
  const json = (body: unknown, status = 200) =>
    new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  type Server = {
    formats?: unknown;
    connection?: Record<string, unknown>;
    search?: () => Response;
    save?: () => Response | Promise<Response>;
  };

  async function render({ formats = { formats: [jaeger, kubernetesLogs, dataPrepper] }, connection = {}, search, save }: Server = {}) {
    window.history.replaceState(null, "", "/connection/search?tab=traces");
    const saved: Array<{ url: string; body: unknown }> = [];
    let index: string | undefined;
    const fetchMock = vi.fn(async (url: string, init?: RequestInit) => {
      const { pathname, searchParams } = new URL(url, window.location.origin);
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as { properties: { index: string } };
        saved.push({ url, body });
        const response = (await save?.()) ?? json({});
        if (response.ok) index = body.properties.index;
        return response;
      }
      if (pathname.endsWith("/browser/formats")) return json(formats);
      if (pathname.endsWith("/browser/traces"))
        return search?.() ?? (searchParams.get("index") || index ? json(empty) : json(missing("otel-traces-*"), 404));
      return json({ id: "search", name: "Search", ...connection });
    });
    vi.stubGlobal("fetch", fetchMock);
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
    await act(async () => { root.render(<QueryClientProvider client={new QueryClient()}><ConnectionOtel id="search" name="Search" /></QueryClientProvider>); });
    const searches = () => fetchMock.mock.calls.map(([url]) => new URL(url, window.location.origin)).filter(url => url.pathname.endsWith("/browser/traces"));
    return { fetchMock, saved, searches };
  }
  const buttons = (label: string) => Array.from(container.querySelectorAll("button")).filter(button => button.textContent === label);
  const row = (index: string) => {
    const found = container.querySelector<HTMLElement>(`[data-format-index="${index}"]`);
    if (!found) throw new Error(`no detected format row for ${index}`);
    return found;
  };
  const press = async (element: HTMLElement, label: string) => {
    const button = Array.from(element.querySelectorAll("button")).find(candidate => candidate.textContent === label);
    if (!button) throw new Error(`no ${label} button`);
    await act(async () => button.click());
  };

  it("offers the trace formats the cluster has in place of the error", async () => {
    await render({ formats: { formats: [jaeger, kubernetesLogs, dataPrepper], truncated: true, truncateReason: "only the first 50 index families were checked" } });
    await vi.waitFor(() => expect(container.querySelector("[data-format-index]")).not.toBeNull());
    expect(container.textContent).toContain("No traces at otel-traces-*. This cluster has:");
    expect(Array.from(container.querySelectorAll("[data-format-index]"), element => element.getAttribute("data-format-index")))
      .toEqual(["jaeger-span-*", "otel-v1-apm-span-*"]);
    expect(row("jaeger-span-*").textContent).toContain("Jaeger spans");
    expect(row("jaeger-span-*").textContent).toContain("New index today or yesterday");
    expect(container.textContent).toContain("only the first 50 index families were checked");
    expect(container.textContent).not.toContain("no OpenSearch index matches");
    expect(buttons("Retry")).toHaveLength(0);
  });

  it("names the index the server searched, which only it can resolve through a nested connection", async () => {
    await render({ connection: { properties: { connection: "connection://nested" } }, search: () => json(missing("gone-*"), 404) });
    await vi.waitFor(() => expect(container.textContent).toContain("No traces at gone-*. This cluster has:"));
  });

  describe("a save that finishes late", () => {
    const delayedSave = () => {
      let finish!: () => void;
      const response = new Promise<Response>(resolve => { finish = () => resolve(json({})); });
      return { finish: () => act(async () => { finish(); await new Promise(resolve => setTimeout(resolve, 20)); }), save: () => response };
    };

    it("keeps the format the reader picked in the meantime", async () => {
      const { finish, save } = delayedSave();
      const { saved, searches } = await render({ save });
      await vi.waitFor(() => expect(buttons("Save to connection")).toHaveLength(2));
      await press(row("otel-v1-apm-span-*"), "Save to connection");
      await press(row("jaeger-span-*"), "Use now");
      await vi.waitFor(() => expect(container.textContent).not.toContain("This cluster has:"));
      const before = searches().length;
      await finish();
      expect(saved).toHaveLength(1);
      const address = new URLSearchParams(window.location.search);
      expect([address.get("index"), address.get("format")]).toEqual(["jaeger-span-*", "jaeger"]);
      expect(searches()).toHaveLength(before);
    });

    it("leaves the address alone once the tab is closed", async () => {
      const { finish, save } = delayedSave();
      const { saved } = await render({ save });
      await vi.waitFor(() => expect(buttons("Save to connection")).toHaveLength(2));
      await press(row("jaeger-span-*"), "Save to connection");
      await act(async () => root.render(null));
      window.history.replaceState(null, "", "/connection/search?tab=browser");
      await finish();
      expect(saved).toHaveLength(1);
      expect(window.location.search).toBe("?tab=browser");
    });
  });

  it("offers only Use now on a read-only connection", async () => {
    await render({ connection: { read_only: true } });
    await vi.waitFor(() => expect(buttons("Use now")).toHaveLength(2));
    expect(buttons("Save to connection")).toHaveLength(0);
  });

  it("shows why a format cannot be read, and collapses older indexes", async () => {
    await render({ formats: { formats: [jaeger, unreadable, oldJaeger] } });
    await vi.waitFor(() => expect(container.querySelector("[data-format-index]")).not.toBeNull());
    expect(row("spans-custom").textContent).toContain("duration has no recognized source unit");
    expect(row("spans-custom").querySelectorAll("button")).toHaveLength(0);
    expect(container.textContent).not.toContain("jaeger-span-archive-*");
    await press(container, "Show 1 older");
    expect(row("jaeger-span-archive-*").textContent).toContain("Last new index 48 days ago");
  });

  it("points only the address at a format on Use now", async () => {
    const { saved, searches } = await render();
    await vi.waitFor(() => expect(buttons("Use now")).toHaveLength(2));
    await press(row("jaeger-span-*"), "Use now");
    await vi.waitFor(() => expect(container.textContent).not.toContain("This cluster has:"));
    const address = new URLSearchParams(window.location.search);
    expect([address.get("tab"), address.get("index"), address.get("format")]).toEqual(["traces", "jaeger-span-*", "jaeger"]);
    expect(searches().at(-1)!.searchParams.get("index")).toBe("jaeger-span-*");
    expect(saved).toEqual([]);
  });

  it("writes the format to the connection on Save and searches again without naming it in the address", async () => {
    const { saved, searches } = await render();
    await vi.waitFor(() => expect(buttons("Save to connection")).toHaveLength(2));
    await press(row("otel-v1-apm-span-*"), "Save to connection");
    await vi.waitFor(() => expect(container.textContent).not.toContain("This cluster has:"));
    expect(saved).toEqual([{ url: "/api/v1/connection/search", body: { properties: { index: "otel-v1-apm-span-*", format: "flat" } } }]);
    expect(new URLSearchParams(window.location.search).get("index")).toBeNull();
    expect(searches()).toHaveLength(2);
  });

  it("shows why a save was refused and keeps the offer", async () => {
    await render({ save: () => json({ code: "read_only", message: "connections in shared are read-only" }, 405) });
    await vi.waitFor(() => expect(buttons("Save to connection")).toHaveLength(2));
    await press(row("jaeger-span-*"), "Save to connection");
    await vi.waitFor(() => expect(container.querySelector('[role="alert"]')?.textContent).toContain("connections in shared are read-only"));
    expect(container.textContent).toContain("This cluster has:");
  });

  it.each([
    { kind: "plain text", response: () => new Response("cluster unreachable\n", { status: 400 }), message: "cluster unreachable" },
    { kind: "another coded", response: () => json({ code: "bad_request", message: "lookback is not a duration" }, 400), message: "lookback is not a duration" },
  ])("shows a $kind failure as its message, with no offer", async ({ response, message }) => {
    const { fetchMock } = await render({ search: response });
    await vi.waitFor(() => expect(container.querySelector('[role="alert"]')?.textContent).toContain(message));
    expect(container.textContent).not.toContain("{");
    expect(fetchMock.mock.calls.some(([url]) => url.includes("/browser/formats"))).toBe(false);
  });
});
