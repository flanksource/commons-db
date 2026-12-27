/** @vitest-environment jsdom */
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { TraceTable } from "./connectionTraceTable";

const event = { timestamp: "", name: "rpc_completed", sql: "", rawStatement: "", durationMs: 0, cpuMs: 0, logicalReads: 0, writes: 0, rowCount: 0, database: "", username: "", clientApp: "", errorMessage: "" };
let root: Root;
let container: HTMLDivElement;
const buttons = () => [...document.querySelectorAll("button")].filter((each) => each.textContent === "Show plan");

beforeEach(async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  container = document.body.appendChild(document.createElement("div"));
  root = createRoot(container);
  await act(async () =>
    root.render(
      <QueryClientProvider client={new QueryClient()}>
        <TraceTable
          id="c1"
          empty=""
          onEditor={() => undefined}
          rows={[
            { ...event, key: "1", sql: "SELECT 1", database: "warehouse" },
            { ...event, key: "2" },
            { ...event, key: "3", sql: "SELECT 2", errorMessage: "conversion failed" },
          ]}
        />
      </QueryClientProvider>,
    ),
  );
});
afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  vi.unstubAllGlobals();
});

it("estimates a statement's plan in its own database, and shows why it could not", async () => {
  const fetcher = vi.fn().mockResolvedValue(new Response("SHOWPLAN permission denied", { status: 400 }));
  vi.stubGlobal("fetch", fetcher);
  expect(buttons()).toHaveLength(1);
  await act(async () => buttons()[0]!.click());
  await vi.waitFor(() => expect(document.querySelector('[role="alert"]')?.textContent).toBe("SHOWPLAN permission denied"));
  expect(fetcher).toHaveBeenCalledWith(
    "/api/v1/connection/c1/browser/explain",
    expect.objectContaining({ method: "POST", body: JSON.stringify({ sql: "SELECT 1", database: "warehouse" }) }),
  );
});
