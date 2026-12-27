// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Workspace } from "./workspacesModel";
import { WorkspacesTree } from "./workspacesTree";

const workspace = (kind: string, host: string): Workspace => ({
  id: host, kind, host, tools: ["query"], toolsDiscovered: true, resolved: true,
  scopes: [{ connectionId: host, reference: `connection://${host}`, label: "main", type: kind }],
});

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  // jsdom has none.
  Element.prototype.scrollIntoView = vi.fn();
});
afterEach(() => {
  vi.unstubAllGlobals();
  document.body.replaceChildren();
});

async function show(workspaces: Workspace[], props: { selectedKey?: string } = {}) {
  const container = document.createElement("div");
  document.body.appendChild(container);
  const onOpen = vi.fn();
  const onSelect = vi.fn();
  await act(async () => {
    createRoot(container).render(
      <QueryClientProvider client={new QueryClient()}>
        <WorkspacesTree workspaces={workspaces} views={new Map()} openView={undefined} selectedKey={props.selectedKey}
          selectedConnection={undefined} pending={new Set()} connectionIn={({ scopes }) => scopes[0]!.connectionId} onSelect={onSelect} onOpen={onOpen} />
      </QueryClientProvider>,
    );
  });
  const rows = () => Array.from(container.querySelectorAll("[role=treeitem]"), (row) => row.getAttribute("aria-label"));
  const click = (name: string) => act(async () => { (container.querySelector(`[role=treeitem][aria-label="${name}"] > div`) ?? container.querySelector<HTMLElement>(`[aria-label="${name}"]`)!).dispatchEvent(new MouseEvent("click", { bubbles: true })); });
  const type = (text: string) =>
    act(async () => {
      const input = container.querySelector<HTMLInputElement>("input")!;
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
  return { container, rows, click, type, onOpen, onSelect };
}

const listing = (names: string[]) =>
  Response.json({ kind: "database", items: names.map((name) => ({ name })) });

it("lists what a host holds under it once it is open, and opens one", async () => {
  const fetch = vi.fn(async (_url: string) => listing(["orders", "users"]));
  vi.stubGlobal("fetch", fetch);
  const { rows, click, onSelect } = await show([workspace("sql_server", "a.example.com"), workspace("redis", "r.example.com")]);
  expect(fetch).not.toHaveBeenCalled();

  await click("a.example.com");
  await vi.waitFor(() => expect(rows()).toEqual(["Redis", "r.example.com", "SQL Server", "a.example.com", "Query", "orders", "users"]));
  expect(fetch.mock.calls.map(([url]) => url)).toEqual(["/api/v1/connection/a.example.com/browser/contents"]);
  await click("users");
  expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ type: "content", kind: "database", name: "users" }));

  await click("r.example.com");
  expect(fetch).toHaveBeenCalledTimes(1);
});

it("shows the first of a long list, the open one and, when asked or searched, the rest", async () => {
  const names = Array.from({ length: 40 }, (_, index) => `db${String(index).padStart(2, "0")}`);
  vi.stubGlobal("fetch", vi.fn(async () => listing(names)));
  const { rows, click, type } = await show([workspace("postgres", "a.example.com")], { selectedKey: "a.example.com/in/db30" });
  const databases = () => rows().filter((row) => row!.startsWith("db"));
  await click("a.example.com");
  await vi.waitFor(() => expect(databases()).toEqual([...names.slice(0, 15), "db30"]));
  await type("db39");
  await vi.waitFor(() => expect(databases()).toEqual(["db39"]));
  await type("");
  await vi.waitFor(() => expect(rows()).toContain("24 more databases"));
  await click("24 more databases");
  expect(databases()).toEqual(names);
});

it("says why a host's contents could not be listed, and asks again when clicked", async () => {
  const fetch = vi.fn(async () => new Response("login failed", { status: 422 }));
  vi.stubGlobal("fetch", fetch);
  const { container, rows, click } = await show([workspace("postgres", "a.example.com")]);
  await click("a.example.com");
  await vi.waitFor(() => expect(rows()).toContain("Could not list databases. Retry"));
  expect(container.querySelector('[title="login failed"]')).not.toBeNull();
  fetch.mockResolvedValue(listing(["orders"]));
  await click("Could not list databases. Retry");
  await vi.waitFor(() => expect(rows()).toContain("orders"));
});

it("lists hosts under their connection type, collapsing and expanding the types without opening a host", async () => {
  const { container, rows, click, onOpen } = await show([
    workspace("sql_server", "a.example.com"), workspace("postgres", "b.example.com"), workspace("sql_server", "c.example.com"),
  ]);
  const all = ["PostgreSQL", "b.example.com", "SQL Server", "a.example.com", "c.example.com"];
  expect(rows()).toEqual(all);
  await click("Collapse all types");
  expect(rows()).toEqual(["PostgreSQL", "SQL Server"]);
  // The disclosure arrow, then the type's own icon.
  expect(Array.from(container.querySelectorAll("[role=treeitem]"), (row) => row.querySelectorAll("svg, img").length)).toEqual([2, 2]);
  await click("Expand all types");
  expect(rows()).toEqual(all);
  expect(onOpen).not.toHaveBeenCalled();
});
