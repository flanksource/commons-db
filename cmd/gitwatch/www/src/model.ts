export type Tone = "ok" | "bad" | "warn" | "running" | "done" | "none";
export type Kind = "push" | "pull_request" | "check" | "repository" | "other";

export interface Check {
  name: string;
  state: string;
  tone: Tone;
  url?: string;
  startedAt?: string;
  completedAt?: string;
}

/** One line of the view, as the server sends it (internal/watch/row.go). */
export type Row = {
  /** Set for a row of an L0 table: several checks share the key of their commit. */
  id?: string;
  key: string;
  at: string;
  changedAt: string;
  kind: Kind;
  repository?: string;
  sender?: string;
  title: string;
  verb?: string;
  state?: string;
  tone: Tone;
  thread: string;
  branch?: string;
  sha?: string;
  url?: string;
  checks?: Check[];
  /** When a check ran; a row of several has none. */
  startedAt?: string;
  completedAt?: string;
};

export interface List {
  total: number;
  rows: Row[];
}

export interface Repository {
  name: string;
  events: number;
  buckets: { events: number; failed?: boolean }[];
}

export interface Overview {
  catchingUp: boolean;
  accounts: string[];
  lastEventAt?: string;
  failing: List;
  running: List;
  ready: List;
  repositories: Repository[];
}

export interface Setup {
  secret: string;
  webhookUrl: string;
  startedAt: string;
  receivedAt?: string;
  rejectedAt?: string;
}

/** What the page knows: rows are keyed, oldest first. */
export interface View {
  rows: Map<string, Row>;
  overview?: Overview;
}

export type Message =
  | { name: "snapshot"; data: { rows: Row[]; overview: Overview } }
  | { name: "rows"; data: Row[] }
  | { name: "overview"; data: Overview };

export const maxRows = 500;

/** A changed row keeps its place, so that the list does not jump about. */
export function receive(view: View, message: Message): View {
  if (message.name === "overview") return { ...view, overview: message.data };
  const whole = message.name === "snapshot";
  const rows = new Map(whole ? [] : view.rows);
  for (const row of whole ? message.data.rows : message.data) rows.set(row.key, row);
  for (const key of rows.keys()) {
    if (rows.size <= maxRows) break;
    rows.delete(key);
  }
  return { rows, overview: whole ? message.data.overview : view.overview };
}

export interface Filter {
  repository: string;
  kind: "" | "failed" | Kind;
  text: string;
}

export const everything: Filter = { repository: "", kind: "", text: "" };

/** The rows that match, newest first. */
export function select(rows: Iterable<Row>, filter: Filter): Row[] {
  const text = filter.text.trim().toLowerCase();
  return [...rows].reverse().filter((row) =>
    (!filter.repository || row.repository === filter.repository) &&
    (!filter.kind || (filter.kind === "failed" ? row.kind === "check" && row.tone === "bad" : row.kind === filter.kind)) &&
    (!text || [row.title, row.branch, row.sender, row.repository, row.sha].some((value) => value?.toLowerCase().includes(text))));
}

/** How many rows are new or changed since the list was held. */
export function changedSince(held: Map<string, Row>, rows: Map<string, Row>): number {
  let count = 0;
  for (const [key, row] of rows) if (held.get(key)?.changedAt !== row.changedAt) count++;
  return count;
}

/** The row of the live view with a key. The lists also have rows that the events no longer do. */
export function rowOf(key: string, view: View): Row | undefined {
  const lists = view.overview ? [view.overview.failing, view.overview.running, view.overview.ready] : [];
  return view.rows.get(key) ?? lists.flatMap((list) => list.rows).find((row) => row.key === key);
}

export const quietAfter = 15 * 60_000;

/** How long nothing came, in words, or nothing while that is not long. */
export function quietFor(overview: Overview | undefined, now: number): string | undefined {
  if (!overview?.lastEventAt) return undefined;
  const ms = now - Date.parse(overview.lastEventAt);
  return ms < quietAfter ? undefined : ago(ms);
}

export function ago(ms: number): string {
  for (const [unit, size] of [["day", 86_400_000], ["hour", 3_600_000], ["minute", 60_000]] as const) {
    const count = Math.floor(ms / size);
    if (count > 0) return `${count} ${unit}${count === 1 ? "" : "s"}`;
  }
  return `${Math.max(0, Math.floor(ms / 1000))}s`;
}

export function clock(at: string, now: number): string {
  const date = new Date(at);
  if (date.toDateString() === new Date(now).toDateString()) return date.toLocaleTimeString(undefined, { hour12: false });
  return date.toLocaleDateString(undefined, { day: "numeric", month: "short" }) + " " +
    date.toLocaleTimeString(undefined, { hour12: false, hour: "2-digit", minute: "2-digit" });
}

/** An address to link to. Whoever reports a check chooses its address. */
export function link(url?: string): string | undefined {
  return url && /^https?:\/\//i.test(url) ? url : undefined;
}

export const validOrganization = (name: string) => /^[A-Za-z0-9][A-Za-z0-9-]*$/.test(name);

export function forwardCommand(organization: string, setup: Setup): string {
  return ["gh webhook forward", `--org=${organization}`, "--events='*'", `--secret=${setup.secret}`, `--url=${setup.webhookUrl}`].join(" \\\n  ");
}

export type Table = "pull-requests" | "branches" | "checks" | "repositories" | "accounts";

/** A row of an L0 table, as the server sends it (internal/watch/caches.go). */
export interface CacheRow extends Record<string, unknown> {
  key: string;
  at: string;
  repository?: string;
  name?: string;
  sha?: string;
  url?: string;
  label?: string;
  tone?: Tone;
  thread?: string;
  number?: number;
  title?: string;
  author?: string;
  head?: string;
  base?: string;
  type?: string;
  branch?: string;
  startedAt?: string;
  completedAt?: string;
  durationMs?: number;
  defaultBranch?: string;
  visibility?: string;
  archived?: boolean;
  login?: string;
  installation?: number;
  suspended?: boolean;
}

/** The line of the live view for a row of an L0 table, under the key that it has there. */
export function lineOf(table: Table, of: CacheRow): Row {
  const row: Row = { id: of.key, key: `${table}/${of.key}`, at: of.at, changedAt: of.at, kind: "other", title: of.name ?? "", tone: of.tone ?? "none",
    repository: of.repository, state: of.label, sha: of.sha, url: of.url, thread: of.thread ?? of.key };
  switch (table) {
    case "pull-requests":
      return { ...row, key: `pull/${of.key.slice(of.key.indexOf("/") + 1)}`, kind: "pull_request", title: `#${of.number} ${of.title}`, sender: of.author, branch: of.head, verb: `${of.head} into ${of.base}` };
    case "branches":
      return { ...row, kind: "push", branch: of.name };
    case "checks":
      return { ...row, key: `checks/${of.repository}/${of.sha}`, kind: "check", verb: of.type?.replaceAll("_", " "), branch: of.branch, startedAt: of.startedAt, completedAt: of.completedAt, thread: `${of.repository}@${of.branch || of.sha}` };
    case "repositories":
      return { ...row, kind: "repository", verb: of.defaultBranch && `default branch ${of.defaultBranch}`, state: of.archived ? "Archived" : of.visibility && of.visibility[0].toUpperCase() + of.visibility.slice(1) };
    case "accounts":
      return { ...row, title: of.login ?? "", verb: of.installation ? `App installation ${of.installation}` : "", state: of.suspended ? "Suspended" : "", tone: of.suspended ? "warn" : "none" };
  }
}

/** How long a check has run, or nothing when that is not known. */
export function ranFor({ tone, startedAt, completedAt }: Pick<Check, "tone" | "startedAt" | "completedAt">, now: number): number | undefined {
  if (!startedAt || (!completedAt && tone !== "running")) return undefined;
  return Math.max(0, (completedAt ? Date.parse(completedAt) : now) - Date.parse(startedAt));
}

/** The checks of one branch, as the server counts them (internal/watch/folders.go). */
export type CheckFolder = {
  repository: string;
  branch: string;
  checks: number;
  tones: Partial<Record<Tone, number>>;
  at: string;
};

/** The folders at a path: repositories, and the branches in one. The newest comes first, as in folders. */
export function foldersAt(folders: CheckFolder[], repository?: string): (CheckFolder & { key: string })[] {
  const out = new Map<string, CheckFolder & { key: string }>();
  for (const folder of folders) {
    if (repository !== undefined && folder.repository !== repository) continue;
    const key = repository === undefined ? folder.repository : folder.branch;
    const sum = out.get(key) ?? { ...folder, key, checks: 0, tones: {} };
    sum.checks += folder.checks;
    for (const [tone, count] of Object.entries(folder.tones) as [Tone, number][]) sum.tones = { ...sum.tones, [tone]: (sum.tones[tone] ?? 0) + count };
    out.set(key, sum);
  }
  return [...out.values()];
}

/** The fields that any of the rows has: what names a row first, its key and address last. */
export function fieldsOf(rows: CacheRow[]): string[] {
  const place = (field: string) => ["repository", "name", "login", "number", "title"].includes(field) ? 0 : ["key", "url"].includes(field) ? 2 : 1;
  return [...new Set(rows.flatMap(Object.keys))].sort((a, b) => place(a) - place(b));
}

export type Picked = Record<string, string>;
export const newest = { key: "at", dir: "desc" } as const;

/** The registry's query for a page of an L0 table: the server filters, sorts and pages. */
export function matching({ search, fields, picked, sort, page, pageSize }: {
  search: string; fields: string[]; picked: Picked; sort: { key: string; dir: "asc" | "desc" } | null; page: number; pageSize: number;
}): Record<string, string> {
  const { key, dir } = sort ?? newest;
  const params: Record<string, string> = { order: `${key}.${dir},key.asc`, limit: String(pageSize), offset: String(page * pageSize) };
  for (const [field, value] of Object.entries(picked)) if (value) params[field] = `eq.${value}`;
  const words = search.trim();
  if (words) params.or = `(${fields.map((field) => `${field}.ilike.${JSON.stringify(`*${words}*`)}`).join(",")})`;
  return params;
}
