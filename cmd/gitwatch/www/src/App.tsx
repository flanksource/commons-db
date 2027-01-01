import { lazy, Suspense, useEffect, useState } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { AppShell, ThemeSwitcher } from "@flanksource/clicky-ui/components";
import { Badge, Callout } from "@flanksource/clicky-ui/data";
import { Feed, Live } from "./Live";
import { Setup } from "./Setup";
import { ago, clock, quietFor, type Overview, type Table, type View } from "./model";
import { listOf, routeOf, sectionsOf, trailOf, type Route } from "./navigation";
import { useNow, useView } from "./useView";

// The metrics viewer is large, and the live view needs none of it.
const CacheTable = lazy(() => import("./Caches").then(({ CacheTable }) => ({ default: CacheTable })));
const RepositoryPage = lazy(() => import("./Caches").then(({ RepositoryPage }) => ({ default: RepositoryPage })));
const Metrics = lazy(() => import("./Caches").then(({ Metrics }) => ({ default: Metrics })));
const EventDetails = lazy(() => import("./Details").then(({ EventDetails }) => ({ default: EventDetails })));
const RowDetails = lazy(() => import("./Details").then(({ RowDetails }) => ({ default: RowDetails })));

const client = new QueryClient({ defaultOptions: { queries: { retry: 1 } } });

function useHash() {
  const [hash, setHash] = useState(() => location.hash);
  useEffect(() => {
    // The shell's links push to the history, which changes no hash by itself.
    const changed = () => setHash(location.hash);
    addEventListener("popstate", changed);
    return () => removeEventListener("popstate", changed);
  }, []);
  return hash;
}

export function App() {
  const { view, lost } = useView();
  const now = useNow();
  const route = routeOf(useHash());
  // The first run has nothing to show, so it starts with how to get events.
  const [first, setFirst] = useState(false);
  const { overview } = view;
  useEffect(() => {
    if (overview && !overview.catchingUp) setFirst((was) => was || !overview.lastEventAt);
  }, [overview]);
  const at: Route = route ?? { id: first ? "setup" : "live" };
  return (
    <QueryClientProvider client={client}>
      <AppShell className="h-dvh" contentWidth="full" brand={<strong className="text-base">gitwatch</strong>} navSections={sectionsOf(at, overview)} collapsedStorageKey="gitwatch.sidebar"
        sidebarFooter={<ThemeSwitcher />} nav={<Heading at={at} overview={overview} lost={lost} now={now} />}>
        <div className="flex h-full flex-col">
          <Trouble overview={overview} lost={lost} now={now} />
          <Suspense fallback={<p className="p-density-4 text-sm text-muted-foreground" role="status">Loading</p>}>
            {at.id === "setup" ? <Setup account={overview?.accounts[0]} /> : (
              <>
                {/* The list stays under a row's page, to come back to as it was. */}
                <div className={at.row === undefined ? column : "hidden"}><List at={{ ...at, row: undefined, part: undefined }} view={view} now={now} /></div>
                {at.row !== undefined && <div className={column} key={at.row}>{listOf(at) === "live" ? <EventDetails view={view} at={at} /> : <RowDetails table={listOf(at) as Table} view={view} at={at} />}</div>}
              </>
            )}
          </Suspense>
        </div>
      </AppShell>
    </QueryClientProvider>
  );
}

const column = "flex min-h-0 flex-1 flex-col gap-density-3 p-density-3";

function List({ at, view, now }: { at: Route; view: View; now: number }) {
  const list = listOf(at);
  if (at.id === "metrics") return <Metrics at={at} />;
  if (at.id === "live") return <Live view={view} now={now} at={at} />;
  const rows = list === "live" ? <Feed view={view} now={now} at={at} /> : <CacheTable key={list} table={list as Table} at={at} />;
  return at.id === "repositories" && at.repository ? <RepositoryPage at={at}>{rows}</RepositoryPage> : rows;
}

interface Connection { overview?: Overview; lost: boolean; now: number }

function troubleOf({ overview, lost, now }: Connection): string {
  if (lost) return "Reconnecting";
  if (!overview) return "Connecting";
  if (overview.catchingUp) return "Catching up";
  const quiet = quietFor(overview, now);
  return quiet ? `No events for ${quiet}` : "";
}

function Heading({ at, ...connection }: Connection & { at: Route }) {
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
      <Trail at={at} />
      <Status {...connection} />
    </div>
  );
}

function Trail({ at }: { at: Route }) {
  const trail = trailOf(at);
  const here = at.row === undefined ? trail.pop()?.label : "Details";
  return (
    <h1 className="flex min-w-0 flex-wrap items-center gap-x-2 text-base font-semibold">
      {trail.map(({ label, to }) => <span key={to} className="flex items-center gap-x-2"><a className="text-primary hover:underline" href={to}>{label}</a><span className="text-muted-foreground" aria-hidden="true">/</span></span>)}
      <span>{here}</span>
    </h1>
  );
}

function Status(connection: Connection) {
  const { overview, lost, now } = connection;
  const trouble = troubleOf(connection), last = overview?.lastEventAt;
  const fine = last ? <Badge tone="success">Live</Badge> : <Badge tone="info">Waiting for events</Badge>;
  return (
    <>
      <span role="status">{trouble ? <Badge tone="warning">{trouble}</Badge> : fine}</span>
      {last && <span className="text-sm text-muted-foreground">{lost || quietFor(overview, now) ? `last event at ${clock(last, now)}` : `last event ${ago(now - Date.parse(last))} ago`}</span>}
    </>
  );
}

function Trouble({ overview, lost, now }: Connection) {
  const [title, text] = lost ? ["The connection to gitwatch dropped.", "Trying again every few seconds. What you missed appears once it is back."]
    : overview?.catchingUp ? ["These are the saved rows.", "gitwatch has just started and is reading its event log. The page updates when it is done."]
    : quietFor(overview, now) ? ["The organization may just be quiet.", "If not, gh webhook forward may have stopped. Check the terminal it runs in, or open Connect for the command. Events sent while it is stopped will be missing."]
    : [];
  return title ? <div className="px-density-3 pt-density-3"><Callout variant="warning" label={title}>{text}</Callout></div> : null;
}
