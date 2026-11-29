// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { OperationsApiClient, ResultRenderContext } from "@flanksource/clicky-ui";
import { afterEach, describe, expect, it, vi } from "vitest";
import { profileRowDetailsResult } from "./profileRowDetails";

let root: Root | undefined;
let container: HTMLDivElement | undefined;
afterEach(async () => {
  await act(async () => root?.unmount());
  container?.remove();
  vi.unstubAllGlobals();
});

// The rows a filter change is replacing stay on screen while the next page
// loads, so the loading bar is the only sign the table is about to change.
function renderProfileResult(loading: boolean) {
  const context = {
    response: {
      parsed: {
        node: {
          kind: "table",
          columns: [{ name: "operationName", label: "Operation" }],
          rows: [{ cells: { operationName: { kind: "text", plain: "GET /health", text: "GET /health" } } }],
        },
      },
    },
    loading,
    defaultView: null,
  } as unknown as ResultRenderContext;
  return profileRowDetailsResult(context, {} as OperationsApiClient, "profile-otel", []);
}

async function mount(node: ReactNode) {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  await act(async () => {
    root!.render(<QueryClientProvider client={new QueryClient()}>{node}</QueryClientProvider>);
  });
  return container;
}

describe("profile row details table", () => {
  it.each([
    [true, true],
    [false, false],
  ])("shows the loading bar over the previous rows while a refetch is loading (loading=%s)", async (loading, shown) => {
    const page = await mount(renderProfileResult(loading));

    expect(page.textContent).toContain("GET /health");
    expect(page.querySelector('[data-testid="data-table-loading-bar"]') != null).toBe(shown);
  });
});
