import { describe, expect, it } from "vitest";
import { surfaceLockedValues } from "./surfaceLockedValues";

const os = "connection://opensearch/OS";
const gavel = "connection://default/gavel";

describe("surfaceLockedValues", () => {
  it.each([
    { name: "no selection", selected: [], expected: undefined },
    { name: "one connection", selected: [os], expected: { connection: os } },
    { name: "several connections, comma-joined", selected: [os, gavel], expected: { connection: `${os},${gavel}` } },
  ])("narrows the profiles list by the global selection: $name", ({ selected, expected }) => {
    expect(surfaceLockedValues({ surfaceKey: "profiles", selected, source: undefined })).toEqual(expected);
  });

  it("pins the chosen source on that profile's runs as __connection", () => {
    expect(surfaceLockedValues({ surfaceKey: "profile-logs", selected: [gavel], source: os })).toEqual({
      __connection: os,
    });
  });

  it("leaves a profile on its stored connection until a source is chosen", () => {
    expect(surfaceLockedValues({ surfaceKey: "profile-logs", selected: [os], source: undefined })).toBeUndefined();
  });

  it("pins nothing on any other surface", () => {
    expect(surfaceLockedValues({ surfaceKey: "connection", selected: [os], source: os })).toBeUndefined();
  });
});
