import { describe, expect, it } from "vitest";
import { logTraceRoute, tracesProfileFor } from "./logTraceLink";

const profile = (name: string, render: string, connection: string, params: { name: string; role: string }[] = []) => ({
  profile: name, render, params, provider: { type: "postgres", connection: `connection://${connection}` },
});
const logs = profile("App Logs", "logs", "a/one");
const same = profile("Service Traces", "traces", "a/one", [
  { name: "since", role: "time-from" }, { name: "until", role: "time-to" },
]);
const other = profile("Other Traces", "traces", "a/two");

describe("the trace a log line opens", () => {
  it("is looked up on the same connection, else in the only traces profile", () => {
    expect(tracesProfileFor("profile-app-logs", [logs, other, same])).toBe(same);
    expect(tracesProfileFor("profile-app-logs", [logs, other])).toBe(other);
    expect(tracesProfileFor("profile-app-logs", [logs, other, profile("Third", "traces", "a/three")])).toBeUndefined();
    expect(tracesProfileFor("profile-app-logs", [logs])).toBeUndefined();
  });

  it("covers the time around the line under the profile's own parameter names", () => {
    expect(logTraceRoute(same, "abc", "2026-12-22T18:26:27.689Z")).toBe(
      "/profile-service-traces?since=2026-12-22T17%3A26%3A27.689Z&until=2026-12-22T19%3A26%3A27.689Z&trace=abc",
    );
    expect(logTraceRoute(same, "abc", "")).toBe("/profile-service-traces?trace=abc");
  });
});
