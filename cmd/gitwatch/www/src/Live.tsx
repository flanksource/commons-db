import { useEffect, useRef, useState } from "react";
import { Button, Tabs } from "@flanksource/clicky-ui/components";
import { RowsTable } from "./RowsTable";
import { addressOf, go, type Route } from "./navigation";
import { changedSince, everything, select, type Filter, type List, type Overview, type Row, type View } from "./model";

const kinds: [Filter["kind"], string][] = [["", "All"], ["push", "Pushes"], ["pull_request", "Pull requests"], ["check", "Checks"],
  ["failed", "Failed"], ["repository", "Repositories"], ["other", "Other"]];
const isNewFor = 2500;

type Look = "failing" | "running" | "ready";
const looks: { id: Look; label: string; none: string }[] = [
  { id: "failing", label: "Failing", none: "No open pull request is failing." },
  { id: "running", label: "Checks running", none: "No checks are running." },
  { id: "ready", label: "Open, not failing", none: "No other pull requests are open." },
];

/** What happens, and what needs a look now. */
export function Live({ view, now, at }: { view: View; now: number; at: Route }) {
  const look = looks.find(({ id }) => id === at.tab);
  const { overview } = view;
  return (
    <>
      <Tabs aria-label="Live" value={look?.id ?? "events"} onChange={(tab) => go({ id: "live", tab: tab === "events" ? undefined : tab })}
        tabs={[{ id: "events", label: "Events" }, ...looks.map(({ id, label }) => ({ id, label, count: overview?.[id].total }))]} />
      {look ? <Now key={look.id} list={overview?.[look.id]} none={look.none} overview={overview} at={at} /> : <Feed view={view} now={now} at={at} />}
    </>
  );
}

const open = (at: Route) => (row: Row) => addressOf({ ...at, row: row.key });

function Now({ list, none, overview, at }: { list?: List; none: string; overview?: Overview; at: Route }) {
  const hidden = list ? list.total - list.rows.length : 0;
  return <RowsTable rows={list?.rows ?? []} time="Changed" what={{ key: "title", label: "What" }} state="state" commit open={open(at)} loading={!overview} emptyMessage={none}
    footer={hidden > 0 ? `The newest ${list!.rows.length} of ${list!.total}` : undefined} />;
}

/** Everything that happens, newest first. */
export function Feed({ view, now, at }: { view: View; now: number; at: Route }) {
  const [filter, setFilter] = useState(everything);
  const [held, setHeld] = useState<{ rows: Map<string, Row>; byScroll: boolean }>();
  const feed = useRef<HTMLDivElement>(null);
  const fresh = held ? changedSince(held.rows, view.rows) : 0;
  const resume = () => {
    if (feed.current) feed.current.scrollTop = 0;
    setHeld(undefined);
  };
  useEffect(() => {
    const element = feed.current;
    const scrolled = () => {
      const top = element?.scrollTop ?? 0;
      // Rows that move while they are read are hard to follow.
      if (top > 24) setHeld((held) => held ?? { rows: view.rows, byScroll: true });
      else if (top <= 0) setHeld((held) => (held?.byScroll ? undefined : held));
    };
    element?.addEventListener("scroll", scrolled);
    return () => element?.removeEventListener("scroll", scrolled);
  }, [view.rows]);
  return (
    <>
      {fresh > 0 && <Button onClick={resume}>Show {fresh} new {fresh === 1 ? "event" : "events"}</Button>}
      <RowsTable rows={select((held?.rows ?? view.rows).values(), { ...filter, repository: at.repository ?? "" })} time="Time" what={{ key: "title", label: "What happened" }} state="state" commit
        filters={{ hint: "Filter by branch, title or person", text: filter.text, search: (text) => setFilter((filter) => ({ ...filter, text })), choices: kinds, chosen: filter.kind, choose: (kind) => setFilter({ ...filter, kind: kind as Filter["kind"] }),
          action: <Button variant="outline" size="sm" onClick={held ? resume : () => setHeld({ rows: view.rows, byScroll: false })}>{held ? "Resume" : "Pause"}</Button> }}
        open={open(at)} scrollContainerRef={feed} loading={!view.overview}
        getRowClassName={(row) => `transition-colors duration-700 ${now - Date.parse(row.changedAt) < isNewFor ? "bg-primary/10" : ""}`}
        emptyMessage={view.rows.size === 0 ? "Nothing has happened yet." : "No events match these filters."} />
    </>
  );
}
