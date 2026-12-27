// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { OperationsApiClient } from "@flanksource/clicky-ui";
import { afterEach, describe, expect, it, vi } from "vitest";
import { DetectedFormats } from "./detectedFormats";
import { jaeger, kubernetesLogs } from "./connectionFormats.fixtures";

vi.mock("@flanksource/clicky-ui/profiles", async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  ProfileWizard: ({ initialValue }: { initialValue: Record<string, unknown> }) => (
    <pre data-testid="wizard">{JSON.stringify(initialValue)}</pre>
  ),
}));

const client = {
  getOpenAPISpec: async () => ({
    paths: {
      "/api/v1/profile": {
        post: { responses: {}, "x-clicky": { surface: "profiles", verb: "create", scope: "collection" } },
      },
    },
  }),
} as unknown as OperationsApiClient;

let root: Root;
let container: HTMLDivElement;
let queryClient: QueryClient;
afterEach(async () => {
  await act(async () => root?.unmount());
  container?.remove();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

async function render(
  formats: () => Promise<Response> | Response,
  connection: Record<string, unknown> = {},
  { address = "/connection/search?tab=browser", tracesPath }: { address?: string; tracesPath?: string } = {},
) {
  window.history.replaceState(null, "", address);
  const fetchMock = vi.fn(async (url: string, _init?: RequestInit) =>
    url.endsWith("/browser/formats")
      ? formats()
      : json({ id: "search", name: "Example Search", namespace: "agents", ...connection }),
  );
  vi.stubGlobal("fetch", fetchMock);
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  queryClient = new QueryClient();
  await act(async () => {
    root.render(
      <QueryClientProvider client={queryClient}>
        <DetectedFormats id="search" client={client} {...(tracesPath ? { tracesPath } : {})} />
      </QueryClientProvider>,
    );
  });
  return fetchMock;
}

const button = (label: string) =>
  Array.from(container.querySelectorAll("button")).find((candidate) => candidate.textContent === label);

describe("DetectedFormats on the connection page", () => {
  it("says it is looking while the cluster is inspected", async () => {
    await render(() => new Promise<Response>(() => undefined));
    expect(container.querySelector('[role="status"]')?.textContent).toContain("Detecting log and trace formats");
  });

  it("opens the profile wizard on the detected draft, against this connection, and saves nothing", async () => {
    const fetchMock = await render(() => json({ formats: [jaeger, kubernetesLogs] }), { read_only: true });
    await vi.waitFor(() => expect(button("Create logs profile")?.disabled).toBe(false));
    expect(button("Save to connection")).toBeUndefined();
    expect(container.querySelector('[data-testid="wizard"]')).toBeNull();
    await act(async () => button("Create logs profile")!.click());
    const draft = JSON.parse(container.querySelector('[data-testid="wizard"]')!.textContent!);
    expect(draft).toEqual({
      ...kubernetesLogs.profile,
      provider: { ...kubernetesLogs.profile!.provider, connection: "connection://agents/Example Search" },
    });
    expect(fetchMock.mock.calls.filter(([, init]) => init?.method && init.method !== "GET")).toEqual([]);
  });

  it("goes to the traces tab pointed at a format on Use now", async () => {
    await render(() => json({ formats: [jaeger] }));
    await vi.waitFor(() => expect(button("Use now")).toBeDefined());
    await act(async () => button("Use now")!.click());
    const address = new URLSearchParams(window.location.search);
    expect([address.get("tab"), address.get("index"), address.get("format")]).toEqual(["traces", "jaeger-span-*", "jaeger"]);
  });

  it("opens the host's own traces route on Use now", async () => {
    await render(() => json({ formats: [jaeger] }), {}, { address: "/sources/search/logs", tracesPath: "/sources/search/traces" });
    await vi.waitFor(() => expect(button("Use now")).toBeDefined());
    await act(async () => button("Use now")!.click());
    const { pathname, search } = window.location;
    const address = new URLSearchParams(search);
    expect([pathname, address.get("index"), address.get("format")]).toEqual(["/sources/search/traces", "jaeger-span-*", "jaeger"]);
  });

  it("has the data sources read again once a format is saved", async () => {
    await render(() => json({ formats: [jaeger] }));
    queryClient.setQueryData(["connection-workspaces"], []);
    await vi.waitFor(() => expect(button("Save to connection")).toBeDefined());
    await act(async () => button("Save to connection")!.click());
    await vi.waitFor(() => expect(queryClient.getQueryState(["connection-workspaces"])?.isInvalidated).toBe(true));
  });

  it("marks the family the connection already uses and does not offer to save it again", async () => {
    await render(() => json({ formats: [{ ...jaeger, current: true }] }), {
      properties: { index: "jaeger-span-*", format: "jaeger" },
    });
    await vi.waitFor(() => expect(container.textContent).toContain("in use"));
    expect(button("Use now")).toBeDefined();
    expect(button("Save to connection")).toBeUndefined();
  });

  it("still offers to save when the connection names the index with another format", async () => {
    await render(() => json({ formats: [{ ...jaeger, current: true }] }), { properties: { index: "jaeger-span-*" } });
    await vi.waitFor(() => expect(button("Save to connection")).toBeDefined());
  });

  it("shows a failed detection as an error that can be retried", async () => {
    await render(() => new Response("resolve connection: secret not found", { status: 422 }));
    await vi.waitFor(() => expect(container.querySelector('[role="alert"]')?.textContent).toContain("secret not found"));
    expect(button("Retry")).toBeDefined();
  });

  it("says so when the cluster holds no known format", async () => {
    await render(() => json({ formats: [] }));
    await vi.waitFor(() => expect(container.textContent).toContain("No known log or trace format was found on this cluster."));
  });
});
