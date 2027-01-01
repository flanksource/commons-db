import { useEffect, useState, type ReactNode } from "react";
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
  const { data: checks, error } = useCacheResource<CacheRow>({ base, resource: "checks", enabled: Boolean(row.sha && row.repository),
    params: { repository: `eq.${row.repository}`, sha: `eq.${row.sha}`, type: "in.(check_run,status)", order: "name.asc" } });
  const logged = view.rows.get(row.key) ?? related[0];
  const url = link(row.url);
  const tabs = [
    ...(row.sha ? [{ id: "checks", label: "Checks", count: checks?.total }] : []),
    { id: "events", label: "Events", count: related.length },
    ...(logged ? [{ id: "logged", label: "Latest event as logged" }] : []),
  ];
  const part = tabs.find(({ id }) => id === at.part)?.id ?? tabs[0].id;
  const live = (other: Row) => addressOf({ id: "live", row: other.key });
  return (
    <>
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
      <Tabs aria-label="Details" value={part} onChange={(part) => go({ ...at, part })} tabs={tabs} />
      {part === "checks" && <RowsTable rows={(checks?.rows ?? []).map((check) => lineOf("checks", check))} time="Changed" what={{ key: "name", label: "Check" }} state="label" duration="durationMs"
        open={(check) => addressOf({ id: "checks", repository: check.repository, branch: check.branch ?? "", row: check.id })} loading={!checks && !error} error={error?.message} emptyMessage="No check of this commit is known." />}
      {part === "events" && <RowsTable rows={related} time="Time" what={{ key: "title", label: "What happened" }} state="state" open={live} emptyMessage="Its events are no longer in the list." />}
      {part === "logged" && logged && <Logged key={logged.key + logged.changedAt} row={logged} />}
    </>
  );
}

function Fact({ name, children }: { name: string; children?: ReactNode }) {
  return children ? <div className="flex items-baseline gap-1.5"><dt className="text-muted-foreground">{name}</dt><dd className="wrap-anywhere">{children}</dd></div> : null;
}

function Logged({ row }: { row: Row }) {
  const [event, setEvent] = useState<unknown>();
  const [error, setError] = useState("");
  useEffect(() => {
    const stop = new AbortController();
    const load = async () => {
      const response = await fetch("/api/event?row=" + encodeURIComponent(row.key), { signal: stop.signal });
      if (!response.ok) throw new Error(await response.text());
      setEvent(await response.json());
    };
    load().catch((reason) => { if (!stop.signal.aborted) setError(`Could not read the event: ${reason}`); });
    return () => stop.abort();
  }, [row.key]);
  if (error) return <p className="text-sm text-destructive" role="alert">{error}</p>;
  return event ? <div className="min-h-0 flex-1 overflow-auto"><JsonView data={event} /></div> : <p className="text-sm text-muted-foreground" role="status">Loading</p>;
}
