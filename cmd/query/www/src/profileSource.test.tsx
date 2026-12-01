import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import {
  compatibleConnectionOptions,
  profileConnectionTypes,
  profileSourceReference,
} from "./profileConnectionFilter";
import { ProfileSourceSelect, ProfileSourceView } from "./profileSource";
import type { ProfileDocument } from "./reconcileModel";

const profiles: ProfileDocument[] = [
  { profile: "Logs", provider: { type: "opensearch", connection: "connection://OS" } },
  { profile: "Logs: oipa", imports: ["Logs"] },
  { profile: "Inline", provider: { type: "postgres", connection: "postgres://user:secret@db/app" } },
  { profile: "Bare", provider: { type: "postgres" } },
];

describe("profileSourceReference", () => {
  it.each([
    { surfaceKey: "profile-logs", reference: "connection://OS" },
    { surfaceKey: "profile-logs-oipa", reference: "connection://OS" },
    { surfaceKey: "profile-bare", reference: undefined },
    { surfaceKey: "profile-missing", reference: undefined },
    // An inline DSN carries credentials, so it is never offered as a crumb.
    { surfaceKey: "profile-inline", reference: undefined },
  ])("reads $surfaceKey as $reference", ({ surfaceKey, reference }) => {
    expect(profileSourceReference(surfaceKey, profiles)).toBe(reference);
  });
});

describe("ProfileSourceView", () => {
  it("links the source to its connection page", () => {
    const html = renderToStaticMarkup(
      <ProfileSourceView reference="connection://oipa/k3s" connectionId="abc 123" />,
    );
    expect(html).toContain('href="/connection/abc%20123"');
    expect(html).toContain("oipa/k3s");
    expect(html).toContain('title="Source connection connection://oipa/k3s"');
  });

  it("names a source with no stored connection without linking it", () => {
    const html = renderToStaticMarkup(<ProfileSourceView reference="connection://gone" />);
    expect(html).not.toContain("<a ");
    expect(html).toContain("gone");
    expect(html).toContain("No stored connection matches connection://gone");
  });
});

describe("profileConnectionTypes", () => {
  it("reads the types the server derived for the profile's effective provider", () => {
    const documents: ProfileDocument[] = [
      { profile: "Logs", connectionTypes: ["opensearch", "elasticsearch"] },
      { profile: "Bespoke" },
    ];
    expect(profileConnectionTypes("profile-logs", documents)).toEqual(["opensearch", "elasticsearch"]);
    expect(profileConnectionTypes("profile-bespoke", documents)).toEqual([]);
    expect(profileConnectionTypes("profile-missing", documents)).toEqual([]);
  });
});

describe("compatibleConnectionOptions", () => {
  const rows = [
    { id: "1", name: "OS", namespace: "opensearch", type: "opensearch" },
    { id: "2", name: "es", type: "elasticsearch" },
    { id: "3", name: "gavel", namespace: "default", type: "postgres" },
  ];

  it("offers only connections of a type the provider takes, by canonical reference", () => {
    expect(compatibleConnectionOptions(rows, ["opensearch", "elasticsearch"])).toEqual([
      { value: "connection://es", label: "es" },
      { value: "connection://opensearch/OS", label: "opensearch/OS" },
    ]);
  });
});

describe("ProfileSourceSelect", () => {
  const options = [
    { value: "connection://es", label: "es" },
    { value: "connection://opensearch/OS", label: "opensearch/OS" },
  ];
  const render = (value: string | undefined) =>
    renderToStaticMarkup(
      <ProfileSourceSelect stored="connection://OS" value={value} options={options} onChange={() => undefined} />,
    );

  it("marks the stored connection as the default while no source is chosen", () => {
    const html = render(undefined);
    expect(html).toContain("OS (stored)");
    expect(html).not.toContain("data-source-override");
    expect(html).not.toContain("Reset to stored connection");
  });

  it("flags a chosen source as an override and offers a reset to the stored one", () => {
    const html = render("connection://es");
    expect(html).toContain('data-source-override="true"');
    expect(html).toContain('aria-label="Reset to stored connection (OS)"');
    expect(html).toContain("OS (stored)");
  });

  it("keeps a chosen source that no stored connection matches visible, as not found", () => {
    expect(render("connection://gone")).toContain("connection://gone (not found)");
  });
});
