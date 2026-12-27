import { describe, expect, it } from "vitest";
import type { ConnectionRow } from "./connectionRowsQuery";
import { logTraceRoute, tracesProfileFor } from "./logTraceLink";

const profile = (name: string, render: string, connection: string, params: { name: string; role: string; type?: string }[] = []) => ({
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

  it("follows the source the logs were read from, never guessing another", () => {
    const source = "connection://a/two";
    expect(tracesProfileFor("profile-app-logs", [logs, other, same], { source })).toBe(other);
    expect(tracesProfileFor("profile-app-logs", [logs, same], { source })).toBeUndefined();
    const rows = [{ id: "1", name: "two", namespace: "a" }] as ConnectionRow[];
    const bare = profile("Bare", "traces", "two");
    expect(tracesProfileFor("profile-app-logs", [logs, bare, same], { source, connections: rows })).toBe(bare);
  });

  it("uses window parameters a profile imports", () => {
    const base = profile("Base", "table", "a/one", [{ name: "since", role: "time-from" }, { name: "until", role: "time-to" }]);
    const importing = { ...profile("Importing", "traces", "a/one", [{ name: "until", role: "time-to", type: "date" }]), imports: ["Base"] };
    expect(logTraceRoute(importing, "abc", "2026-12-22T18:26:27.689Z", { profiles: [base, importing] })).toBe(
      "/profile-importing?since=2026-12-22T17%3A26%3A27.689Z&until=2026-12-23T19%3A26%3A27.689Z&trace=abc",
    );
  });

  it("covers the time around the line under the profile's own parameter names", () => {
    expect(logTraceRoute(same, "abc", "2026-12-22T18:26:27.689Z", { profiles: [same] })).toBe(
      "/profile-service-traces?since=2026-12-22T17%3A26%3A27.689Z&until=2026-12-22T19%3A26%3A27.689Z&trace=abc",
    );
    expect(logTraceRoute(same, "abc", "", { profiles: [same] })).toBe("/profile-service-traces?trace=abc");
  });

  it("stays on the connection the page names, whichever one the profile remembers", () => {
    expect(logTraceRoute(same, "abc", "", { profiles: [same], connection: "connection://a/two" })).toBe(
      "/profile-service-traces?__connection=connection%3A%2F%2Fa%2Ftwo&trace=abc",
    );
  });
});
