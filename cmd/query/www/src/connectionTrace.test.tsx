/** @vitest-environment jsdom */
// Verifies ConnectionTrace stops its trace session through the session API's
// stop route, from the Stop button and when the page unmounts.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ConnectionTrace } from "./connectionTrace";

vi.mock("@flanksource/clicky-ui/profiles", () => ({
  browserBaseUrl: (id: string) => `/api/v1/connection/${id}/browser`,
  useInspection: () => ({ databases: [], loading: false, error: undefined }),
}));

const SCHEMA = {
  "x-order": ["database", "events", "duration"],
  properties: {
    duration: { type: "string", title: "Capture for", format: "duration", default: "5m", "x-suggestions": ["5m"] },
    events: { type: "array", title: "Events", items: { type: "string", enum: ["rpc_completed"] } },
    database: { type: "string", title: "Database", "x-options": "databases" },
  },
};

const STOP_URL = "/api/v1/sessions/s1/stop";

type Deferred = { resolve: (response: Response) => void };

function json(body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

const PROFILE = "connection-c1-sql-xevent";
const EVENT = { name: "rpc_completed", sql: "SELECT 1", rawStatement: "", database: "sales", durationMs: 12, cpuMs: 1, logicalReads: 3, writes: 0, rowCount: 1, username: "", clientApp: "", errorMessage: "" };
let session: Record<string, unknown>;
let events: string;
const onEditor = vi.fn();

let fetchMock: ReturnType<typeof vi.fn>;
let pendingStart: Deferred | undefined;
let container: HTMLDivElement;
let root: Root;

function serveTraceAPI(deferStart: boolean) {
  fetchMock = vi.fn((url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    if (method === "POST" && url === "/api/v1/connection/c1/trace/sessions") {
      if (!deferStart) return Promise.resolve(json({ id: "s1", state: "running" }));
      return new Promise<Response>((resolve) => {
        pendingStart = { resolve };
      });
    }
    if (method === "POST" && url === STOP_URL)
      return Promise.resolve(json({ id: "s1", state: "stopped" }));
    if (method === "GET" && url === "/api/v1/connection/c1/trace/sessions")
      return Promise.resolve(json(SCHEMA));
    if (method === "GET" && url === "/api/v1/sessions/s1")
      return Promise.resolve(json(session));
    if (method === "GET" && url === "/api/v1/sessions/s1/events?format=ndjson")
      return Promise.resolve(new Response(events));
    return Promise.resolve(new Response("404 page not found", { status: 404 }));
  });
  vi.stubGlobal("fetch", fetchMock);
}

function button(label: string): HTMLButtonElement {
  const found = Array.from(container.querySelectorAll("button")).find(
    (candidate) => candidate.textContent === label,
  );
  if (!found) throw new Error(`no ${label} button`);
  return found;
}

async function click(label: string) {
  await act(async () => {
    button(label).click();
  });
}

async function resolveStart() {
  await act(async () => {
    pendingStart?.resolve(json({ id: "s1", state: "running" }));
  });
}

function Linked({ to }: { to?: string }) {
  const [selected, onSelect] = useState(to);
  return <ConnectionTrace id="c1" selected={selected} onSelect={onSelect} onEditor={onEditor} earlier={<p>Earlier traces</p>} />;
}

async function unmount() {
  await act(async () => {
    root.unmount();
  });
}

function expectStopSent() {
  expect(fetchMock).toHaveBeenCalledWith(STOP_URL, { method: "POST" });
  const methods = fetchMock.mock.calls.map(
    ([, init]) => (init as RequestInit | undefined)?.method,
  );
  expect(methods).not.toContain("DELETE");
}

describe("ConnectionTrace stop", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    pendingStart = undefined;
    session = { id: "s1", state: "running", profile: PROFILE };
    events = "";
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    container.remove();
    vi.unstubAllGlobals();
  });

  async function mount(to?: string) {
    await act(async () => {
      root.render(
        <QueryClientProvider client={new QueryClient()}>
          <Linked {...(to ? { to } : {})} />
        </QueryClientProvider>,
      );
    });
  }

  it("offers the controls the trace's schema describes and starts with what was chosen", async () => {
    serveTraceAPI(false);
    await mount();
    await vi.waitFor(() => expect(container.querySelectorAll("[data-filter-bar-item]")).toHaveLength(3));
    expect(Array.from(container.querySelectorAll<HTMLElement>("[data-filter-bar-item]"), (item) => item.dataset.filterBarItem)).toEqual(["database", "events", "duration"]);
    expect(container.querySelector("[data-filter-bar-item=duration]")!.textContent).toContain("5m");
    await act(async () => { container.querySelector<HTMLInputElement>("input[aria-label=Events]")!.focus(); });
    const option = await vi.waitFor(() => {
      const found = Array.from(document.querySelectorAll<HTMLElement>("[role=option]")).find((candidate) => candidate.textContent?.includes("rpc_completed"));
      if (!found) throw new Error("no rpc_completed option");
      return found;
    });
    await act(async () => { option.click(); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 600)); });
    await click("Start");
    const [, init] = fetchMock.mock.calls.find(([, sent]) => (sent as RequestInit | undefined)?.method === "POST")!;
    expect(JSON.parse((init as RequestInit).body as string)).toEqual({ events: ["rpc_completed"] });
    await unmount();
  });

  it("shows an ended trace by its link, opens a statement in the editor, and leaves it alone when the page goes", async () => {
    serveTraceAPI(false);
    session = { id: "s1", state: "stopped", profile: PROFILE, warnings: ["lost 2 event(s)"] };
    events = `${JSON.stringify({ sequence: 1, row: EVENT })}\n`;
    await mount("s1");
    await vi.waitFor(() => expect(container.querySelector("tbody")!.textContent).toContain("SELECT 1"));
    expect(container.textContent).toContain("lost 2 event(s)");
    expect(button("Stop").disabled).toBe(true);
    await click("Open in editor");
    expect(onEditor).toHaveBeenCalledWith("SELECT 1", "sales");

    await click("All traces");
    expect(container.textContent).toContain("Earlier traces");
    await unmount();
    expect(fetchMock.mock.calls.some(([url]) => url === STOP_URL)).toBe(false);
  });

  it("refuses a link to another connection's trace", async () => {
    serveTraceAPI(false);
    session = { id: "s1", state: "stopped", profile: "connection-other-sql-xevent" };
    await mount("s1");
    await vi.waitFor(() => expect(container.querySelector('[role="alert"]')?.textContent).toBe("This trace is of another connection."));
    await unmount();
  });

  it("stops a running trace from the Stop button", async () => {
    serveTraceAPI(false);
    await mount();
    await click("Start");
    await click("Stop");

    expectStopSent();
    expect(container.querySelector('[role="alert"]')).toBeNull();
    await unmount();
  });

  it("stops a running trace when the page unmounts", async () => {
    serveTraceAPI(false);
    await mount();
    await click("Start");
    await unmount();

    expectStopSent();
  });

  it("stops a trace whose start returns after Stop was pressed", async () => {
    serveTraceAPI(true);
    await mount();
    await click("Start");
    await click("Stop");
    await resolveStart();

    expectStopSent();
    expect(container.querySelector('[role="alert"]')).toBeNull();
    await unmount();
  });

  it("stops a trace whose start returns after the page unmounted", async () => {
    serveTraceAPI(true);
    await mount();
    await click("Start");
    await unmount();
    await resolveStart();

    expectStopSent();
  });
});
