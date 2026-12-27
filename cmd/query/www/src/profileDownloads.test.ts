// @vitest-environment jsdom
import { expect, it } from "vitest";
import { followProfileDownload } from "./profileDownloads";

it("follows a saved profile's download, keeping its address", () => {
  expect(followProfileDownload("/api/v1/profile/profile-logs?scope=all&format=csv", "a1")).toEqual({
    url: "/api/v1/profile/profile-logs?scope=all&format=csv&__export=a1",
    statusUrl: "/api/v1/profile-export/a1",
  });
});

it.each(["/api/v1/sessions/7/rows?format=csv", "https://other.example.com/api/v1/profile/x"])(
  "leaves %s alone, which the server does not follow",
  (url) => expect(followProfileDownload(url, "a1")).toBeUndefined(),
);
