import { describe, expect, it } from "vitest";
import type { ProfileDocument } from "./reconcileModel";
import { routeScopes, type Workspace } from "./workspacesModel";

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
