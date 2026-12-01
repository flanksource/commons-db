/** @vitest-environment jsdom */

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { RefreshButton } from "./refreshAction";

const profileRows = ["operation-list", "get", "/profile-api-spans", { from: "now-1h" }];
const openTrace = ["open-trace", "spans", "/api/v1/profile-api-spans/traces/abc"];
const openApiSpec = ["openapi-spec"];

describe("RefreshButton", () => {
  let root: Root;
  let queryClient: QueryClient;

  beforeEach(async () => {
    document.body.innerHTML = '<div id="root"></div>';
    root = createRoot(document.getElementById("root")!);
    queryClient = new QueryClient();
    for (const queryKey of [profileRows, openTrace, openApiSpec]) {
      await queryClient.prefetchQuery({ queryKey, queryFn: async () => queryKey[0] });
    }
    await act(async () => {
      root.render(
        <QueryClientProvider client={queryClient}>
          <RefreshButton />
        </QueryClientProvider>,
      );
    });
  });

  afterEach(() => {
    act(() => root.unmount());
  });

  // A relative range such as now-1h is resolved when the query runs, so running
  // it again is what brings in the spans that arrived since the page loaded.
  it("runs the profile's query and any open trace again, and leaves other queries alone", async () => {
    const button = document.querySelector<HTMLButtonElement>("button[aria-label='Refresh']");
    if (!button) throw new Error("no Refresh button");
    await act(async () => button.click());
    expect({
      rows: queryClient.getQueryState(profileRows)?.isInvalidated,
      trace: queryClient.getQueryState(openTrace)?.isInvalidated,
      spec: queryClient.getQueryState(openApiSpec)?.isInvalidated,
    }).toEqual({ rows: true, trace: true, spec: false });
  });
});
