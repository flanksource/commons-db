import { it, expect } from "vitest";
import { split, source, update, parse, variables, prepareRun, changeProtocol } from "./model";
import { events } from "./api";

it("keeps request data for secure variants and clears incompatible protocol options", () => {
  const request = { url: "http://{{host}}/reports/", method: "GET", http: { location: true }, timeout: "5s" };
  expect(changeProtocol(request, "https")).toEqual({ ...request, url: "https://{{host}}/reports/" });
  expect(changeProtocol(request, "ftp")).toEqual({ url: "ftp://{{host}}/reports/", timeout: "5s" });
  expect(changeProtocol({ url: "{{baseUrl}}/reports/" }, "smtp").url).toBe("smtp://example.com/");
});

it("round trips separators and leaves unrelated documents byte-identical", () => {
  const input =
    "# notes\nname: one\nurl: https://example.test\nhttp:\n  location: false # keep\n--- # second\nname: two\nbody: |\n  ---\n";
  const docs = split(input);
  expect(docs).toHaveLength(2);
  expect(source(docs)).toBe(input);
  const value = parse(docs[0].text).value;
  docs[0].text = update(docs[0].text, { ...value, http: { location: true } });
  expect(source(docs)).toBe(input.replace("false", "true"));
});
it("keeps invalid source recoverable", () => {
  expect(parse("url: [").error).toBeTruthy();
  expect(() => update("url: [", { url: "new" })).toThrow();
});
it("selects environment values and rejects duplicate keys", () => {
  expect(variables([{ key: "url", value: "one" }])).toEqual({ url: "one" });
  expect(() =>
    variables([
      { key: "url", value: "one" },
      { key: "url", value: "two" },
    ]),
  ).toThrow();
});
it("rerunning one query preserves other results", () => {
  expect(prepareRun({ a: "ok", b: "ok" }, ["a"])).toEqual({ b: "ok" });
});
it("handles fragmented SSE events", async () => {
  const data = new Response(
    new ReadableStream({
      start(controller) {
        for (const part of ["event: start\ndata: {", '"index":1}\n\n', "event: done\ndata: true\n\n"])
          controller.enqueue(new TextEncoder().encode(part));
        controller.close();
      },
    }),
  );
  const seen: string[] = [];
  await events(data, (event) => seen.push(event));
  expect(seen).toEqual(["start", "done"]);
});
