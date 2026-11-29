import { describe, expect, it } from "vitest";
import {
  connectionReference,
  effectiveProfileConnection,
  profileConnectionSurfaceFilter,
  resolveConnectionReference,
} from "./profileConnectionFilter";
import type { ProfileDocument } from "./reconcileModel";

function doc(name: string, extra: Record<string, unknown> = {}): ProfileDocument {
  return { profile: name, ...extra };
}

const withConnection = (connection: string, type = "opensearch") => ({
  provider: { type, connection },
});

const profiles: ProfileDocument[] = [
  doc("Logs", withConnection("connection://OS")),
  doc("Spans", withConnection("connection://OS")),
  doc("Gavel Sessions", withConnection("connection://gavel", "postgres")),
  doc("Scoped", withConnection("connection://oipa/k3s", "k8s")),
  doc("jms", { provider: { type: "opentelemetry" } }),
  doc("jms.all", { imports: ["jms"], provider: { type: "opentelemetry" } }),
  doc("child-of-logs", { imports: ["Logs"] }),
  doc("override", { imports: ["Logs"], provider: { connection: "connection://gavel" } }),
  doc("Inline", { provider: { type: "postgres", options: { url: "postgres://x" } } }),
];

// Stored connections are namespaced; profiles usually name them by bare name.
const connections = [
  { id: "id-os", name: "OS", namespace: "opensearch" },
  { id: "id-gavel", name: "gavel", namespace: "default" },
  { id: "id-k3s-global", name: "k3s", namespace: "" },
  { id: "id-k3s-oipa", name: "k3s", namespace: "oipa" },
];

const surface = (key: string) => ({ key, entity: key, title: key });

describe("connectionReference", () => {
  it.each([
    { connection: { name: "OS" }, reference: "connection://OS" },
    { connection: { name: "OS", namespace: "" }, reference: "connection://OS" },
    { connection: { name: "k3s", namespace: "oipa" }, reference: "connection://oipa/k3s" },
  ])("names $connection as $reference", ({ connection, reference }) => {
    expect(connectionReference(connection)).toBe(reference);
  });
});

describe("resolveConnectionReference", () => {
  it.each([
    { reference: "connection://OS", resolved: "connection://opensearch/OS" },
    { reference: "connection://opensearch/OS", resolved: "connection://opensearch/OS" },
    { reference: "connection://oipa/k3s", resolved: "connection://oipa/k3s" },
    // A bare name that two rows share prefers the one with no namespace.
    { reference: "connection://k3s", resolved: "connection://k3s" },
    { reference: "id-gavel", resolved: "connection://default/gavel" },
    { reference: "connection://traces/traces", resolved: undefined },
    { reference: "connection://gone", resolved: undefined },
  ])("resolves $reference to $resolved", ({ reference, resolved }) => {
    expect(resolveConnectionReference(reference, connections)).toBe(resolved);
  });
});

describe("effectiveProfileConnection", () => {
  const byName = (name: string) => profiles.find((profile) => profile.profile === name);

  it.each([
    { name: "Logs", connection: "connection://OS" },
    { name: "Inline", connection: undefined },
    { name: "jms.all", connection: undefined },
    // An importing profile inherits its parent's connection, as Resolve does.
    { name: "child-of-logs", connection: "connection://OS" },
    // ...unless it names its own, which wins.
    { name: "override", connection: "connection://gavel" },
  ])("resolves $name to $connection", ({ name, connection }) => {
    expect(effectiveProfileConnection(byName(name)!, profiles)).toBe(connection);
  });

  it.each([
    { name: "an import cycle", chain: [doc("a", { imports: ["b"] }), doc("b", { imports: ["a"] })] },
    { name: "an import that does not exist", chain: [doc("a", { imports: ["gone"] })] },
  ])("gives a profile with $name no connection, as the server's list filter does", ({ chain }) => {
    expect(effectiveProfileConnection(chain[0]!, chain)).toBeUndefined();
  });
});

describe("profileConnectionSurfaceFilter", () => {
  const visible = (selected: string[], keys: string[]) => {
    const accept = profileConnectionSurfaceFilter({ profiles, connections, selected });
    return keys.filter((key) => accept(surface(key)));
  };

  it("keeps every surface when no connection is selected", () => {
    const keys = ["profile-logs", "profile-gavel-sessions", "profile-inline", "profile-unknown"];
    expect(visible([], keys)).toEqual(keys);
  });

  it("keeps only the profiles that use a selected connection", () => {
    expect(
      visible(["connection://opensearch/OS"], ["profile-logs", "profile-spans", "profile-gavel-sessions", "profile-inline"]),
    ).toEqual(["profile-logs", "profile-spans"]);
  });

  it("unions several selected connections and follows imports", () => {
    expect(
      visible(
        ["connection://opensearch/OS", "connection://default/gavel"],
        ["profile-logs", "profile-gavel-sessions", "profile-child-of-logs", "profile-override", "profile-scoped"],
      ),
    ).toEqual(["profile-logs", "profile-gavel-sessions", "profile-child-of-logs", "profile-override"]);
  });

  it("never hides a surface that is not a profile", () => {
    expect(visible(["connection://opensearch/OS"], ["connection", "profiles", "sessions"])).toEqual([
      "connection",
      "profiles",
      "sessions",
    ]);
  });

  it("hides a profile surface that has no stored document while a filter is active", () => {
    expect(visible(["connection://opensearch/OS"], ["profile-unknown"])).toEqual([]);
  });
});
