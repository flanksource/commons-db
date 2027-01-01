import type { ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { Button, Tabs } from "@flanksource/clicky-ui/components";
import { JsonView } from "@flanksource/clicky-ui/data";
import { useCacheResource } from "@flanksource/clicky-ui/hooks";
import { base } from "./Caches";
import { Duration, RowsTable, State } from "./RowsTable";
import { addressOf, go, type Route } from "./navigation";
import { clock, lineOf, link, rowOf, type CacheRow, type Row, type Table, type View } from "./model";

/** The page of a row of the live view. */
export function EventDetails({ view, at }: { view: View; at: Route }) {
  const row = rowOf(at.row!, view);
  if (row) return <Details row={row} view={view} at={at} />;
  return <p className="text-sm text-muted-foreground" role="status">{view.overview ? "This event is no longer in the list." : "Loading"}</p>;
}

/** The page of a row of an L0 table. */
export function RowDetails({ table, view, at }: { table: Table; view: View; at: Route }) {
  const { data, error } = useCacheResource<CacheRow>({ base, resource: table, params: { key: `eq.${at.row}` } });
  if (error) return <p className="text-sm text-destructive" role="alert">{error.message}</p>;
  if (data?.rows[0]) return <Details row={lineOf(table, data.rows[0])} view={view} at={at} />;
  return <p className="text-sm text-muted-foreground" role="status">{data ? "gitwatch no longer holds this." : "Loading"}</p>;
}

/** Everything known of a row, and of its branch or pull request. */
function Details({ row, view, at }: { row: Row; view: View; at: Route }) {
  const related = [...view.rows.values()].reverse().filter((other) => other.thread === row.thread);
  const checks = useChecks(row);
  const logged = view.rows.get(row.key) ?? related[0];
  const tabs = [
    { id: "checks", label: "Checks", count: checks.data?.total, shown: Boolean(row.sha) },
    { id: "events", label: "Events", count: related.length, shown: true },
    { id: "logged", label: "Latest event as logged", shown: Boolean(logged) },
  ].filter(({ shown }) => shown);
  const part = (tabs.find(({ id }) => id === at.part) ?? tabs[0]).id;
  return (
    <>
      <Summary row={row} />
      <Tabs aria-label="Details" value={part} onChange={(part) => go({ ...at, part })} tabs={tabs.map(({ id, label, count }) => ({ id, label, count }))} />
      {part === "checks" && <Checks {...checks} />}
      {part === "events" && <RowsTable rows={related} time="Time" what={{ key: "title", label: "What happened" }} state="state" open={(other) => addressOf({ id: "live", row: other.key })} emptyMessage="Its events are no longer in the list." />}
      {part === "logged" && logged && <Logged row={logged} />}
    </>
  );
}

/** The checks of a row's commit, without the suites and workflows that sum them up. */
function useChecks({ repository, sha }: Row) {
  return useCacheResource<CacheRow>({ base, resource: "checks", enabled: Boolean(sha && repository),
    params: { repository: `eq.${repository}`, sha: `eq.${sha}`, type: "in.(check_run,status)", order: "name.asc" } });
}

function Checks({ data, error }: Pick<ReturnType<typeof useChecks>, "data" | "error">) {
  return <RowsTable rows={(data?.rows ?? []).map((check) => lineOf("checks", check))} time="Changed" what={{ key: "name", label: "Check" }} state="label" duration="durationMs"
    open={(check) => addressOf({ id: "checks", repository: check.repository, branch: check.branch ?? "", row: check.id })} loading={!data && !error} error={error?.message} emptyMessage="No check of this commit is known." />;
}

function Summary({ row }: { row: Row }) {
  const url = link(row.url);
  return (
    <div className="flex flex-wrap items-start justify-between gap-3">
      <div className="min-w-0">
        <h2 className="text-lg font-semibold wrap-anywhere">{row.title}</h2>
        <dl className="mt-1 flex flex-wrap items-center gap-x-5 gap-y-1 text-sm">
          <State row={row} />
          <Fact name="Repository">{row.repository && <a className="text-primary hover:underline" href={addressOf({ id: "repositories", repository: row.repository })}>{row.repository}</a>}</Fact>
          <Fact name="Branch">{row.branch}</Fact>
          <Fact name="Commit">{row.sha && <span className="font-mono text-xs">{row.sha.slice(0, 7)}</span>}</Fact>
          <Fact name="By">{row.sender}</Fact>
          <Fact name="Took">{row.startedAt && <Duration of={row} />}</Fact>
          <Fact name="Changed">{clock(row.at, Date.now())}</Fact>
        </dl>
      </div>
      {url && <Button asChild variant="outline" size="sm"><a href={url} target="_blank" rel="noreferrer">Open on GitHub</a></Button>}
    </div>
  );
}

function Fact({ name, children }: { name: string; children?: ReactNode }) {
  return children ? <div className="flex items-baseline gap-1.5"><dt className="text-muted-foreground">{name}</dt><dd className="wrap-anywhere">{children}</dd></div> : null;
}

function Logged({ row }: { row: Row }) {
  const { data, error } = useQuery({
    queryKey: ["event", row.key, row.changedAt],
    staleTime: Infinity,
    queryFn: async ({ signal }): Promise<unknown> => {
      const response = await fetch("/api/event?row=" + encodeURIComponent(row.key), { signal });
      if (!response.ok) throw new Error(await response.text());
      return response.json();
    },
  });
  if (error) return <p className="text-sm text-destructive" role="alert">Could not read the event: {error.message}</p>;
  return data ? <div className="min-h-0 flex-1 overflow-auto"><JsonView data={data} /></div> : <p className="text-sm text-muted-foreground" role="status">Loading</p>;
}
