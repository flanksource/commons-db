/** @vitest-environment jsdom */
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { EventsTool, HistoryTool, MetricsTool } from "./recordingTools";

type Session = { id: string; state: string; startedAt: string; stopAt?: string; params?: object };

let sessions: Session[];
let rows: Record<string, object[]>;
let startError: string | undefined;
let calls: string[];
let root: Root;
let client: QueryClient;

const now = () => new Date().toISOString();

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  sessions = []; rows = {}; calls = []; startError = undefined;
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const { pathname } = new URL(url, "http://x");
    const method = init?.method ?? "GET";
    if (method === "POST") calls.push(pathname);
    if (method === "POST" && pathname.startsWith("/api/v1/traces/")) {
      if (startError) return new Response(startError, { status: 400 });
      const { params } = JSON.parse(init!.body as string) as { params: object };
      sessions.unshift({ id: "new", state: "running", startedAt: now(), params });
      return Response.json(sessions[0], { status: 201 });
    }
    if (method === "POST") {
      const id = pathname.split("/")[4];
      sessions = sessions.map((session) => (session.id === id ? { ...session, state: "stopped" } : session));
      return Response.json({});
    }
    if (pathname === "/api/v1/sessions") return Response.json({ items: sessions });
    const id = pathname.split("/")[4]!;
    if (id === "expired") return Response.json({ error: "gone" }, { status: 410 });
    return new Response((rows[id] ?? []).map((row, index) => JSON.stringify({ sequence: index + 1, row })).join("\n"));
  }));
  client = new QueryClient();
  const container = document.body.appendChild(document.createElement("div"));
  root = createRoot(container);
});
afterEach(async () => {
  await act(async () => root.unmount());
  client.clear();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  document.body.replaceChildren();
});

const show = (tool: ReactNode) => act(async () => root.render(<QueryClientProvider client={client}>{tool}</QueryClientProvider>));
const text = () => document.body.textContent ?? "";
const press = (label: string) => act(async () => { [...document.querySelectorAll("button")].find((item) => item.textContent === label)!.click(); });

it("starts recording a server when its metrics are opened, and stops when asked", async () => {
  await show(<MetricsTool connectionId="c1" />);
  await vi.waitFor(() => expect(text()).toContain("Recording"));
  expect(calls).toEqual(["/api/v1/traces/server_activity/sessions"]);
  await vi.waitFor(() => expect([...document.querySelectorAll("button")].map((item) => item.textContent)).toContain("Stop"));
  await press("Stop");
  await vi.waitFor(() => expect(text()).toContain("Not recording"));
  expect(calls).toHaveLength(2);
});

it("joins a recording already running, and leaves one it did not start alone", async () => {
  sessions = [{ id: "theirs", state: "running", startedAt: now() }, { id: "expired", state: "stopped", startedAt: now() }];
  rows.theirs = [
    { key: "metrics//1", record: "metrics", engine: "postgres", sampledAt: now(), metrics: { connections: 4 } },
    { key: "request/1", record: "request", engine: "postgres", sampledAt: now(), startedAt: now(), database: "orders", statement: "SELECT pg_sleep(9)", elapsedMs: 9000, wait: null },
  ];
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"], shouldAdvanceTime: true });
  await show(<HistoryTool connectionId="c2" />);
  await vi.waitFor(() => expect(text()).toContain("SELECT pg_sleep(9)"));
  expect(text()).not.toContain("Waited on");
  await show(null);
  await act(async () => { vi.advanceTimersByTime(10_000); });
  expect(calls).toEqual([]);
});

it("keeps one recording from Metrics to History and stops it a moment after both are left", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"], shouldAdvanceTime: true });
  await show(<MetricsTool key="m" connectionId="c3" />);
  await vi.waitFor(() => expect(text()).toContain("Keep recording"));
  await show(<HistoryTool key="h" connectionId="c3" />);
  await vi.waitFor(() => expect(text()).toContain("Keep recording"));
  await act(async () => { vi.advanceTimersByTime(4_000); });
  expect(calls).toEqual(["/api/v1/traces/server_activity/sessions"]);
  await show(null);
  await act(async () => { vi.advanceTimersByTime(4_000); });
  expect(calls).toEqual(["/api/v1/traces/server_activity/sessions", "/api/v1/sessions/new/stop"]);
});

it("stops with the tab it was started in, unless kept", async () => {
  const sendBeacon = vi.fn();
  vi.stubGlobal("navigator", Object.assign(Object.create(navigator), { sendBeacon }));
  await show(<MetricsTool connectionId="c6" />);
  await vi.waitFor(() => expect(text()).toContain("Keep recording"));
  window.dispatchEvent(new Event("pagehide"));
  expect(sendBeacon).toHaveBeenCalledWith("/api/v1/sessions/new/stop");
  sendBeacon.mockClear();
  await act(async () => { document.querySelector<HTMLInputElement>("input[type=checkbox]")!.click(); });
  window.dispatchEvent(new Event("pagehide"));
  expect(sendBeacon).not.toHaveBeenCalled();
});

it("says why a server cannot be recorded", async () => {
  startError = "login failed";
  await show(<MetricsTool connectionId="c4" />);
  await vi.waitFor(() => expect(document.querySelector("[role=alert]")?.textContent).toBe("login failed"));
  startError = undefined;
  await press("Record");
  await vi.waitFor(() => expect(document.querySelector("[role=alert]")).toBeNull());
});

it("shows a namespace's events alone", async () => {
  const event = (key: string, namespace: string) => ({ key, namespace, type: "Warning", reason: "BackOff", kind: "Pod", name: `${key}-pod`, message: `${key} restarting`, count: 2, lastSeen: now(), firstSeen: now() });
  sessions = [{ id: "all", state: "running", startedAt: now(), params: {} }];
  rows.all = [event("api", "shop"), event("worker", "other")];
  await show(<EventsTool connectionId="c5" within="shop" />);
  await vi.waitFor(() => expect(text()).toContain("api restarting"));
  expect(text()).not.toContain("worker restarting");
  expect(calls).toEqual([]);
});
