import { describe, expect, it } from "vitest";
import { ago, changedSince, everything, fieldsOf, foldersAt, forwardCommand, lineOf, link, maxRows, quietFor, ranFor, receive, matching, rowOf, select, validOrganization, type Overview, type Row, type View } from "./model";

const row = (key: string, edit: Partial<Row> = {}): Row => ({ key, at: "2027-01-01T12:00:00Z", changedAt: "2027-01-01T12:00:00Z", kind: "push", title: key, tone: "none", thread: key, repository: "acme/rules", ...edit });
const list = (...rows: Row[]) => ({ total: rows.length, rows });
const overview = (edit: Partial<Overview> = {}): Overview => ({ catchingUp: false, accounts: ["acme"], failing: list(), running: list(), ready: list(), repositories: [], ...edit });
const view = (...rows: Row[]): View => ({ rows: new Map(rows.map((r) => [r.key, r])), overview: overview() });

describe("receive", () => {
  it("keeps a changed row in its place", () => {
    const next = receive(view(row("a"), row("b")), { name: "rows", data: [row("a", { state: "1 failed" }), row("c")] });
    expect([...next.rows.values()].map((r) => [r.key, r.state])).toEqual([["a", "1 failed"], ["b", undefined], ["c", undefined]]);
  });
  it("replaces everything with a snapshot", () => {
    const next = receive(view(row("a")), { name: "snapshot", data: { rows: [row("b")], overview: overview({ accounts: ["other"] }) } });
    expect([...next.rows.keys()]).toEqual(["b"]);
    expect(next.overview?.accounts).toEqual(["other"]);
  });
  it("drops the oldest rows over the limit", () => {
    const next = receive(view(...Array.from({ length: maxRows }, (_, i) => row(`r${i}`))), { name: "rows", data: [row("new")] });
    expect(next.rows.size).toBe(maxRows);
    expect(next.rows.has("r0")).toBe(false);
    expect(next.rows.has("new")).toBe(true);
  });
});

describe("select", () => {
  const rows = [row("old", { sender: "sam" }), row("bad", { kind: "check", tone: "bad" }), row("warn", { kind: "push", tone: "bad", repository: "acme/web", branch: "fix/Scroll" })];
  const keys = (filter: Partial<typeof everything>) => select(rows, { ...everything, ...filter }).map((r) => r.key);
  it("is newest first", () => expect(keys({})).toEqual(["warn", "bad", "old"]));
  it("filters by repository, kind, failure and text", () => {
    expect(keys({ repository: "acme/web" })).toEqual(["warn"]);
    expect(keys({ kind: "push" })).toEqual(["warn", "old"]);
    expect(keys({ kind: "failed" })).toEqual(["bad"]);
    expect(keys({ text: " scroll " })).toEqual(["warn"]);
    expect(keys({ text: "SAM" })).toEqual(["old"]);
  });
});

it("counts what changed while the list was held", () => {
  const held = view(row("a"), row("b")).rows;
  expect(changedSince(held, view(row("a", { changedAt: "2027-01-01T12:00:05Z" }), row("b"), row("c")).rows)).toBe(2);
});

it("finds a row by its key, in the events or the lists", () => {
  const failing = row("pull/1", { state: "1 failed" }), pushed = row("a");
  const both = { ...view(pushed), overview: overview({ failing: list(failing) }) };
  expect([rowOf("pull/1", both), rowOf("a", both), rowOf("gone", both)]).toEqual([failing, pushed, undefined]);
});

it("says when nothing came for long", () => {
  const now = Date.parse("2027-01-01T12:20:00Z");
  expect(quietFor(overview({ lastEventAt: "2027-01-01T12:00:00Z" }), now)).toBe("20 minutes");
  expect(quietFor(overview({ lastEventAt: "2027-01-01T12:10:00Z" }), now)).toBeUndefined();
  expect(quietFor(overview(), now)).toBeUndefined();
  expect([ago(5000), ago(60_000), ago(7_200_000)]).toEqual(["5s", "1 minute", "2 hours"]);
});

it("links to web addresses only", () => {
  expect(link("https://ci.example/1")).toBe("https://ci.example/1");
  expect(link("javascript:alert(1)")).toBeUndefined();
  expect(link()).toBeUndefined();
});

it("writes the command for one organization", () => {
  expect(["acme", "acme-2", "", "github.com/acme", "a; rm x", "-x"].filter(validOrganization)).toEqual(["acme", "acme-2"]);
  expect(forwardCommand("acme", { secret: "s3", webhookUrl: "http://localhost:8080/webhook", startedAt: "" })).toBe(
    "gh webhook forward \\\n  --org=acme \\\n  --events='*' \\\n  --secret=s3 \\\n  --url=http://localhost:8080/webhook");
});

describe("the query of an L0 table", () => {
  const page = { search: "", fields: ["name", "sha"], picked: {}, sort: null, page: 0, pageSize: 50 };
  it("starts with the newest rows", () => {
    expect(matching(page)).toEqual({ order: "at.desc,key.asc", limit: "50", offset: "0" });
  });
  it("asks the server to filter, sort, search and page", () => {
    expect(matching({ ...page, search: ' a "b", (c ', picked: { status: "completed", type: "" }, sort: { key: "name", dir: "asc" }, page: 2 })).toEqual({
      order: "name.asc,key.asc", limit: "50", offset: "100", status: "eq.completed", or: '(name.ilike."*a \\"b\\", (c*",sha.ilike."*a \\"b\\", (c*")',
    });
  });
});

describe("lineOf", () => {
  const at = "2027-01-01T12:00:00Z";
  it("gives a pull request the key and words of the live view", () => {
    const pull = { key: "gh.github.com.7/4/430", at, repository: "acme/rules", number: 430, title: "Check owners", author: "sam", head: "feature", base: "main", sha: "abc", label: "Open", tone: "ok" as const, thread: "fork/rules@feature" };
    expect(lineOf("pull-requests", pull)).toMatchObject({ key: "pull/4/430", kind: "pull_request", title: "#430 Check owners", sender: "sam", verb: "feature into main", state: "Open", tone: "ok", thread: "fork/rules@feature" });
  });
  it("leads from a check to every check of its commit", () => {
    const all = row("checks/acme/rules/abc", { kind: "check" });
    const line = lineOf("checks", { key: "gh.github.com.7/4/abc/build", at, repository: "acme/rules", name: "build", type: "check_run", sha: "abc", label: "Passed", tone: "ok" });
    expect(line).toMatchObject({ title: "build", verb: "check run", state: "Passed" });
    expect(rowOf(line.key, view(all))).toBe(all);
  });
  it("says when a repository is archived", () => {
    const repository = { key: "a/4", at, name: "acme/rules", defaultBranch: "main", visibility: "private" };
    expect(lineOf("repositories", repository)).toMatchObject({ title: "acme/rules", verb: "default branch main", state: "Private" });
    expect(lineOf("repositories", { ...repository, archived: true }).state).toBe("Archived");
  });
});

describe("fieldsOf", () => {
  it("has every field of any row, the naming ones first and the key and address last", () => {
    expect(fieldsOf([{ key: "1", at: "", name: "a" }, { key: "2", at: "", url: "u", sha: "s" }])).toEqual(["name", "at", "sha", "key", "url"]);
  });
  it("has none without rows", () => expect(fieldsOf([])).toEqual([]));
});

describe("ranFor", () => {
  const startedAt = "2027-01-01T12:00:00Z", now = Date.parse("2027-01-01T12:01:00Z");
  it("is what a check took, or has taken so far", () => {
    expect(ranFor({ tone: "ok", startedAt, completedAt: "2027-01-01T12:00:05Z" }, now)).toBe(5000);
    expect(ranFor({ tone: "running", startedAt }, now)).toBe(60_000);
  });
  it("is unknown without the times", () => {
    expect(ranFor({ tone: "ok", startedAt }, now)).toBeUndefined();
    expect(ranFor({ tone: "running" }, now)).toBeUndefined();
  });
});

describe("foldersAt", () => {
  const at = "2027-01-01T12:00:00Z";
  const folders = [{ repository: "acme/web", branch: "main", checks: 2, tones: { ok: 1, bad: 1 }, at }, { repository: "acme/api", branch: "", checks: 1, tones: { ok: 1 }, at }, { repository: "acme/web", branch: "fix", checks: 3, tones: { ok: 3 }, at }];
  it("adds up the branches of each repository, in the order given", () => {
    expect(foldersAt(folders).map(({ key, checks, tones }) => [key, checks, tones])).toEqual([["acme/web", 5, { ok: 4, bad: 1 }], ["acme/api", 1, { ok: 1 }]]);
  });
  it("has the branches of one repository", () => expect(foldersAt(folders, "acme/web").map(({ key, checks }) => [key, checks])).toEqual([["main", 2], ["fix", 3]]));
  it("keeps the checks without a branch", () => expect(foldersAt(folders, "acme/api").map(({ key }) => key)).toEqual([""]));
});
