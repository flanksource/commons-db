// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { QueryBrowserRequest } from "@flanksource/clicky-ui";
import type { BrowserDescriptor } from "@flanksource/clicky-ui/profiles";
import { afterEach, expect, it, vi } from "vitest";
import { useConnectionQueryState, type ConnectionQueryState } from "./connectionQueryBrowserState";

afterEach(() => vi.unstubAllGlobals());

it("runs in the database it was opened at while the catalog is still loading", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const fetch = vi.fn((url: string, _init?: RequestInit) =>
    url.includes("/inspect") ? new Promise<Response>(() => {}) : Promise.resolve(Response.json({ rows: [] })),
  );
  vi.stubGlobal("fetch", fetch);
  let state!: ConnectionQueryState;
  const Probe = () => {
    state = useConnectionQueryState({
      id: "c1", baseUrl: "/c1/browser", start: { database: "orders" },
      descriptor: { kind: "query", provider: "sqlserver", catalog: true } as BrowserDescriptor,
    });
    return null;
  };
  await act(async () => {
    createRoot(document.createElement("div")).render(<QueryClientProvider client={new QueryClient()}><Probe /></QueryClientProvider>);
  });

  await state.execute({ query: "SELECT 1", options: {} } as QueryBrowserRequest);

  const [, init] = fetch.mock.calls.find(([url]) => url.endsWith("/query"))!;
  expect(JSON.parse(String(init!.body))).toMatchObject({ options: { database: "orders" } });
});
