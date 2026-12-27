// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { downloadExport } from "./connectionQueryExport";

const request = { query: "SELECT 1", options: {}, format: "csv" };
const answers = (...bodies: unknown[]) => {
  const fetcher = vi.fn();
  for (const body of bodies) fetcher.mockResolvedValueOnce(new Response(JSON.stringify(body)));
  vi.stubGlobal("fetch", fetcher);
};
const run = async (onProgress = vi.fn()) => {
  const outcome = downloadExport("/export", request, onProgress).then(
    () => "saved",
    (cause: Error) => cause.message,
  );
  await vi.runAllTimersAsync();
  return outcome;
};

beforeEach(() => vi.useFakeTimers());
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("starts the browser's own download and reports its rows until it is written", async () => {
  answers({ id: "a1" }, { state: "running", rows: 5000 }, { state: "done", rows: 7000 });
  const progress = vi.fn(() => expect(document.querySelector("iframe")?.getAttribute("src")).toBe("/export/a1"));
  expect(await run(progress)).toBe("saved");
  expect(progress.mock.calls).toEqual([[5000], [7000]]);
});

it.each([
  ["a failure partway", { state: "failed", rows: 10, error: "connection reset" }, "connection reset"],
  ["a file cut short", { state: "done", rows: 1500, truncated: true }, "stops after 1,500 rows"],
])("tells of %s", async (_, status, message) => {
  answers({ id: "a1" }, status);
  expect(await run()).toContain(message);
});

it("fails with the server's reason for refusing the export", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("must only read", { status: 400 })));
  expect(await run()).toContain("must only read");
});
