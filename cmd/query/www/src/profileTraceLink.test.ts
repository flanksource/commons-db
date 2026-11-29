import { describe, expect, it } from "vitest";
import type { ClickyColumn, ClickyNode } from "@flanksource/clicky-ui/clicky";
import { cellTraceId, traceIdColumnName, traceViewHref } from "./profileTraceLink";

const trace = "2963f555bcc337250b75f16f9e9261dd";

describe("traceIdColumnName", () => {
  it("is the column the server marked as holding the trace id, whatever it is named", () => {
    // The server's kind is wider than the table component's own kinds.
    const columns = [
      { name: "operationName" },
      { name: "traceID", kind: "trace_id" },
    ] as unknown as ClickyColumn[];
    expect(traceIdColumnName(columns)).toBe("traceID");
  });

  it("is absent when no column is marked, so a name like traceID alone is not enough", () => {
    expect(traceIdColumnName([{ name: "traceID" }, { name: "trace_id" }])).toBeUndefined();
  });
});

const textCell = (fields: Partial<ClickyNode>): ClickyNode => ({ kind: "text", ...fields });

describe("cellTraceId", () => {
  it.each([
    ["the raw filter value", textCell({ plain: "2963…", filterValue: trace }), trace],
    ["the plain text", textCell({ plain: ` ${trace} ` }), trace],
  ])("reads %s", (_name, cell, expected) => {
    expect(cellTraceId(cell)).toBe(expected);
  });

  it.each([[undefined], [textCell({ plain: "  " })], [textCell({})]])(
    "is absent for an empty cell (%j)",
    (cell) => {
      expect(cellTraceId(cell)).toBeUndefined();
    },
  );
});

describe("traceViewHref", () => {
  it("keeps the listing's filters and sets the trace", () => {
    expect(
      traceViewHref({ pathname: "/profile-otel", search: "?filter.serviceName=%21jaeger&offset=0", trace }),
    ).toBe(`/profile-otel?filter.serviceName=%21jaeger&offset=0&trace=${trace}`);
  });

  it("replaces an open trace and span rather than stacking them", () => {
    expect(
      traceViewHref({ pathname: "/profile-otel", search: "?trace=old&span=s1&limit=50", trace, span: "s2" }),
    ).toBe(`/profile-otel?limit=50&trace=${trace}&span=s2`);
  });

  it("returns to the bare listing, filters intact, when no trace is named", () => {
    expect(traceViewHref({ pathname: "/profile-otel", search: `?limit=50&trace=${trace}&span=s1` })).toBe(
      "/profile-otel?limit=50",
    );
    expect(traceViewHref({ pathname: "/profile-otel", search: `?trace=${trace}` })).toBe("/profile-otel");
  });
});
