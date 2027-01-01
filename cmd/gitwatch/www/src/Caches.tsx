import { useState, type ReactNode } from "react";
import { Button, SegmentedControl, Tabs } from "@flanksource/clicky-ui/components";
import { DataTable } from "@flanksource/clicky-ui/data";
import { CacheView } from "@flanksource/clicky-ui/devtools";
import { useCacheResource, type SortState } from "@flanksource/clicky-ui/hooks";
import { CheckFolders } from "./CheckFolders";
import { addressOf, go, labelOf, listOf, repositoryTabs, type Route } from "./navigation";
import type { Filters } from "./filters";
import { RowsTable } from "./RowsTable";
import { fieldsOf, lineOf, link, matching, newest, type CacheRow, type Picked, type Row, type Table } from "./model";

interface Spec {
  /** What a row is, and the field that its column sorts by. */
  what: { key: string; label: string };
  search: string[];
  hint: string;
  choices: [string, Picked][];
  state?: string;
  duration?: string;
  /** Whether a row is about one commit of a repository, and so has details. */
  commit?: boolean;
}

const specs: Record<Table, Spec> = {
  "pull-requests": { what: { key: "title", label: "Pull request" }, search: ["title", "repository", "author", "head", "sha"], hint: "Filter by title, branch or person", state: "label", commit: true,
    choices: [["Open", { label: "Open" }], ["Draft", { label: "Draft" }], ["Merged", { label: "Merged" }], ["Closed", { label: "Closed" }]] },
  branches: { what: { key: "name", label: "Branch" }, search: ["name", "repository", "sha"], hint: "Filter by branch or commit", choices: [], commit: true },
  checks: { what: { key: "name", label: "Check" }, search: ["name", "repository", "branch", "type", "sha"], hint: "Filter by check, branch or commit", state: "label", duration: "durationMs", commit: true,
    choices: [["Failed", { tone: "bad" }], ["Running", { tone: "running" }], ["Passed", { tone: "ok" }], ["Stopped", { tone: "warn" }]] },
  repositories: { what: { key: "name", label: "Repository" }, search: ["name"], hint: "Filter by name", state: "visibility",
    choices: [["Public", { visibility: "public" }], ["Private", { visibility: "private" }], ["Archived", { archived: "true" }]] },
  accounts: { what: { key: "login", label: "Account" }, search: ["login"], hint: "Filter by name", choices: [], state: "suspended" },
};

export const base = "/api/caches";

/** What an L0 cache holds, as rows like those of the live view. */
export function CacheTable({ table, at }: { table: Table; at: Route }) {
  const spec = specs[table];
  const [chosen, choose] = useState("");
  const [foldersOff, setFoldersOff] = useState(false);
  const choice = spec.choices.find(([name]) => name === chosen)?.[1] ?? {};
  const { search, setSearch, updated, rows, narrowed, props } = usePage(table, choice, at);
  const inFolders = table === "checks" && at.branch === undefined && !foldersOff;
  const filters: Filters = { hint: spec.hint, text: search, search: setSearch, chosen, choose,
    choices: spec.choices.length ? [["", "All"], ...spec.choices.map(([name]): [string, string] => [name, name])] : [],
    action: table === "checks" && at.branch === undefined && (
      <SegmentedControl aria-label="Layout" size="sm" value={inFolders ? "folders" : "list"} onChange={(id) => setFoldersOff(id === "list")} options={[{ id: "folders", label: "Folders" }, { id: "list", label: "List" }]} />) };
  const open = table === "repositories" ? (row: Row) => addressOf({ id: "repositories", repository: row.title }) : spec.commit ? (row: Row) => addressOf({ ...at, row: row.id }) : undefined;
  const emptyMessage = narrowed ? "Nothing matches these filters." : "No event has said anything about these yet.";
  if (inFolders) return <CheckFolders at={at} filters={filters} tone={choice.tone} updated={updated} emptyMessage={emptyMessage} />;
  return <RowsTable {...props} rows={rows.map((row) => lineOf(table, row))} time="Changed" what={spec.what} state={spec.state} duration={spec.duration} commit={spec.commit} sortable filters={filters} open={open} emptyMessage={emptyMessage} />;
}

/** A repository's pull requests, branches, checks and events, each in a tab. */
export function RepositoryPage({ at, children }: { at: Route; children: ReactNode }) {
  const only = { repository: `eq.${at.repository}`, limit: "1" };
  const counts: Partial<Record<string, number>> = {
    "pull-requests": useCacheResource({ base, resource: "pull-requests", params: only }).data?.total,
    branches: useCacheResource({ base, resource: "branches", params: only }).data?.total,
    checks: useCacheResource({ base, resource: "checks", params: only }).data?.total,
  };
  const url = link(useCacheResource<CacheRow>({ base, resource: "repositories", params: { name: `eq.${at.repository}` } }).data?.rows[0]?.url);
  return (
    <>
      <div className="flex items-end gap-3">
        <Tabs className="min-w-0 flex-1" aria-label={at.repository} value={listOf(at)} onChange={(tab) => go({ id: at.id, repository: at.repository, tab })} tabs={repositoryTabs.map(({ id, label }) => ({ id, label, count: counts[id] }))} />
        {url && <Button asChild variant="outline" size="sm"><a href={url} target="_blank" rel="noreferrer">Open on GitHub</a></Button>}
      </div>
      {children}
    </>
  );
}

/** How the caches do, and every field of what each holds. */
export function Metrics({ at }: { at: Route }) {
  const table = at.tab && at.tab in specs ? at.tab as Table : undefined;
  return (
    <>
      <Tabs aria-label="Caches" value={table ?? "metrics"} onChange={(tab) => go({ id: "metrics", tab: tab === "metrics" ? undefined : tab })} tabs={[{ id: "metrics", label: "Metrics" }, ...(Object.keys(specs) as Table[]).map((id) => ({ id, label: labelOf(id) }))]} />
      {table ? <Contents key={table} table={table} /> : <CacheView />}
    </>
  );
}

function Contents({ table }: { table: Table }) {
  const { search, setSearch, rows, props } = usePage(table, {}, {});
  const { hint } = specs[table];
  return (
    <DataTable<CacheRow> {...props} data={rows} getRowId={(row) => row.key} density="compact"
      columns={fieldsOf(rows).map((key) => ({ key, label: key, sortable: true, ...(key === "at" && { kind: "timestamp" as const }),
        ...(key === "url" && { render: (value) => link(value as string) ? <a className="text-primary hover:underline" href={value as string} target="_blank" rel="noreferrer">{value as string}</a> : null }) }))}
      externalSearch={{ value: search, onChange: setSearch, placeholder: hint, ariaLabel: hint }} autoFilter={false}
      emptyMessage={search ? "Nothing matches this search." : "This cache is empty."} />
  );
}

/** A page of an L0 table. The server searches, filters, sorts and pages it. */
function usePage(table: Table, choice: Picked, { repository = "", branch }: Pick<Route, "repository" | "branch">) {
  const [search, setSearch] = useState("");
  const [sort, setSort] = useState<SortState | null>(newest);
  const [pageSize, setPageSize] = useState(50);
  const picked: Picked = { ...choice, ...(specs[table].commit && { repository }) };
  // Another selection has other pages, so a page counts only for the one it was turned in.
  const selection = JSON.stringify([picked, branch, search, sort, pageSize]);
  const [turned, setTurned] = useState({ selection, page: 0 });
  const page = turned.selection === selection ? turned.page : 0;
  const params = { ...matching({ search, fields: specs[table].search, picked, sort, page, pageSize }), ...(table === "checks" && branch !== undefined && { branch: `eq.${branch}` }) };
  const { data, error, isFetching, dataUpdatedAt } = useCacheResource<CacheRow>({ base, resource: table, params });
  return {
    search, setSearch, updated: dataUpdatedAt, rows: data?.rows ?? [], narrowed: Boolean(search) || Object.values(choice).some(Boolean),
    props: {
      loading: !data && isFetching, error: error?.message, manualSort: true, sort, onSortChange: setSort, manualFilter: true,
      pagination: { page, pageSize, total: data?.total ?? 0, onPageChange: (page: number) => setTurned({ selection, page }), onPageSizeChange: setPageSize },
    },
  };
}
