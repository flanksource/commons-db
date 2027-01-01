import { describe, expect, it } from "vitest";
import { addressOf, listOf, routeOf, sectionsOf, trailOf, type Route } from "./navigation";

describe("an address", () => {
  it.each<Route>([
    { id: "live" },
    { id: "repositories", repository: "acme/web", tab: "checks" },
    { id: "checks", repository: "acme/web", branch: "feat/a&b?" },
    { id: "checks", repository: "acme/web", branch: "", row: "gh.github.com.7/1/abc/check_run/ci/build #1", part: "events" },
  ])("names %o", (route) => expect(routeOf(addressOf(route))).toEqual(route));
  it("is nothing for a view that there is not", () => expect(routeOf("#nothing")).toBeUndefined());
});

describe("listOf", () => {
  it("is the tab of a repository's page, and else the view", () => {
    expect([listOf({ id: "repositories", repository: "acme/web" }), listOf({ id: "repositories", repository: "acme/web", tab: "checks" }), listOf({ id: "repositories" }), listOf({ id: "live", tab: "failing" })])
      .toEqual(["pull-requests", "checks", "repositories", "live"]);
  });
});

describe("trailOf", () => {
  it("leads back through the folders", () => {
    expect(trailOf({ id: "checks", repository: "acme/web", branch: "main", row: "x" })).toEqual([
      { label: "Checks", to: "#checks" }, { label: "acme/web", to: "#checks/acme/web" }, { label: "main", to: "#checks/acme/web?branch=main" }]);
  });
});

describe("sectionsOf", () => {
  const list = { total: 0, rows: [] };
  const overview = { catchingUp: false, accounts: ["acme"], failing: list, running: list, ready: list, repositories: [{ name: "acme/web", events: 2, buckets: [{ events: 2 }] }] };
  const links = (at: Route) => sectionsOf(at, overview).map(({ items }) => items!.map(({ to, active, label }) => (active ? "*" : "") + label + " " + to));
  it("marks the repository whose page is open, and keeps one that went quiet", () => {
    expect(links({ id: "repositories", repository: "acme/web" })[1]).toEqual(["*web #repositories/acme/web"]);
    expect(links({ id: "repositories", repository: "acme/old" })[1]).toEqual(["web #repositories/acme/web", "*old #repositories/acme/old"]);
  });
  it("marks the view", () => expect(links({ id: "checks", repository: "acme/web" })[0]).toContain("*Checks #checks"));
});
