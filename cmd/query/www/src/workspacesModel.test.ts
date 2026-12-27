import { describe, expect, it } from "vitest";
import { type BrowserDescriptor } from "@flanksource/clicky-ui/profiles";
import { queryStart } from "./connectionQueryStart";
import type { ProfileDocument } from "./reconcileModel";
import { contentRoute, routeScopes, sourceHref, sourceRoute, type SourceRoute, type Workspace } from "./workspacesModel";

const scope = (connectionId: string, type: string) => ({
  connectionId,
  type,
  reference: `connection://agents/${connectionId}`,
  label: connectionId,
});
const workspace: Workspace = {
  id: "search",
  kind: "opensearch",
  host: "search.acme.test",
  tools: ["logs", "traces"],
  toolsDiscovered: true,
  resolved: true,
  scopes: [scope("uat", "opensearch"), scope("prod", "opensearch"), scope("spans", "opentelemetry")],
};
const profiles = [{ profile: "App logs", connectionTypes: ["opensearch"] }] as unknown as ProfileDocument[];
const ids = (route: Parameters<typeof routeScopes>[2]) =>
  routeScopes(workspace, profiles, route).map(({ connectionId }) => connectionId);

describe("routeScopes", () => {
  it("offers every connection to a tool", () => {
    expect(ids({ connectionId: "uat", tool: "logs" })).toEqual(["uat", "prod", "spans"]);
  });

  it("offers a saved view only the connections it can read", () => {
    expect(ids({ connectionId: "uat", view: "profile-app-logs" })).toEqual(["uat", "prod"]);
  });

  it("keeps the connection the route names, so the picker always shows it", () => {
    expect(ids({ connectionId: "spans", view: "profile-app-logs" })).toEqual(["uat", "prod", "spans"]);
  });
});

describe("source routes", () => {
  it.each<[SourceRoute, string]>([
    [{ connectionId: "c1", tool: "logs" }, "/sources/c1/logs"],
    [{ connectionId: "c1", tool: "query", within: "logs-*/a b" }, "/sources/c1/query/in/logs-*%2Fa%20b"],
    [{ connectionId: "c1", view: "in" }, "/sources/c1/view/in"],
  ])("reads back %j", (route, href) => {
    expect(sourceHref(route)).toBe(href);
    expect(sourceRoute(href)).toEqual(route);
  });
});

describe("opening what a host holds", () => {
  const workspace = (kind: string): Workspace => ({
    id: "w", kind, host: "h", tools: [], toolsDiscovered: true, resolved: true,
    scopes: [
      { connectionId: "c1", reference: "connection://a", label: "a", type: kind },
      { connectionId: "c2", reference: "connection://b", label: "b", type: kind, database: "orders" },
    ],
  });

  it("starts in the tool that reads it and keeps one that can", () => {
    expect(contentRoute(workspace("kubernetes"), "payments", { connectionId: "c1" })).toEqual({ connectionId: "c1", tool: "logs", within: "payments" });
    expect(contentRoute(workspace("kubernetes"), "payments", { connectionId: "c1", tool: "query" })).toMatchObject({ tool: "query" });
    expect(contentRoute(workspace("opensearch"), "spans-*", { connectionId: "c1", tool: "traces" })).toMatchObject({ tool: "traces" });
    expect(contentRoute(workspace("opensearch"), "spans-*", { connectionId: "c1", tool: "logs" })).toMatchObject({ tool: "query" });
  });

  it("reads a database through the connection made for it", () => {
    expect(contentRoute(workspace("sql_server"), "orders", { connectionId: "c1", tool: "activity" })).toEqual({ connectionId: "c2", tool: "activity", within: "orders" });
    expect(contentRoute(workspace("sql_server"), "users", { connectionId: "c1" })).toMatchObject({ connectionId: "c1" });
  });
});

describe("where the query browser starts", () => {
  const descriptor = (target?: BrowserDescriptor["target"]) => ({ kind: "query", ...(target ? { target } : {}) }) as BrowserDescriptor;

  it("points it at a database, an index or a namespace", () => {
    expect(queryStart(descriptor(), "orders")).toEqual({ database: "orders" });
    expect(queryStart(descriptor({ kind: "index", label: "Index", option: "index" }), "logs-*")).toEqual({ options: { index: "logs-*" } });
    expect(queryStart(descriptor({ kind: "kubernetes-workload", label: "Workload", kinds: ["pod"] }), "payments")).toEqual({ query: "namespace=payments" });
    expect(queryStart(descriptor(), undefined)).toEqual({});
  });
});
