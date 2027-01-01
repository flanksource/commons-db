import { type AppShellNavSection } from "@flanksource/clicky-ui/components";
import { UiActivity, UiChartBar, UiFolderGit, UiGitBranch, UiGitPr, UiListChecks, UiOrganization, UiPlug } from "@flanksource/clicky-ui/icons";
import type { Overview, Repository, Table } from "./model";

export type ViewID = "live" | "metrics" | "setup" | Table;

interface Place { id: ViewID; label: string; icon: typeof UiActivity }

const activity: Place[] = [
  { id: "live", label: "Live", icon: UiActivity },
  { id: "pull-requests", label: "Pull requests", icon: UiGitPr },
  { id: "branches", label: "Branches", icon: UiGitBranch },
  { id: "checks", label: "Checks", icon: UiListChecks },
];
const more: Place[] = [
  { id: "repositories", label: "Repositories", icon: UiFolderGit },
  { id: "accounts", label: "Accounts", icon: UiOrganization },
  { id: "metrics", label: "Cache metrics", icon: UiChartBar },
  { id: "setup", label: "Connect", icon: UiPlug },
];

/** The tabs of a repository's page. */
export const repositoryTabs: { id: ViewID; label: string }[] = [activity[1], activity[2], activity[3], { id: "live", label: "Live events" }];

/** Where the page is, such as #checks/acme/web?branch=main&row=…, which a link can name too. */
export interface Route {
  id: ViewID;
  repository?: string;
  /** The tab of the view, when it is not the first. */
  tab?: string;
  /** The folder of checks that is open; "" is the one of checks without a branch. */
  branch?: string;
  /** The key of the row whose own page this is, and that page's tab. */
  row?: string;
  part?: string;
}

const params = ["tab", "branch", "row", "part"] as const;

export function routeOf(hash: string): Route | undefined {
  const [path, query] = hash.replace(/^#/, "").split("?");
  const [id, ...name] = path.split("/");
  if (![...activity, ...more].some((place) => place.id === id)) return undefined;
  const route: Route = { id: id as ViewID };
  if (name.length) route.repository = name.join("/");
  const search = new URLSearchParams(query);
  for (const param of params) if (search.has(param)) route[param] = search.get(param)!;
  return route;
}

export function addressOf(route: Route): string {
  const search = new URLSearchParams();
  for (const param of params) if (route[param] !== undefined) search.set(param, route[param]);
  return `#${route.id}${route.repository ? "/" + route.repository : ""}${search.size ? "?" + search : ""}`;
}

export const go = (route: Route) => { location.hash = addressOf(route); };

/** The view that a route's rows come from: a repository's page shows one of several. */
export const listOf = (at: Route): ViewID => at.id === "repositories" && at.repository ? (at.tab as ViewID | undefined) ?? repositoryTabs[0].id : at.id;

const labels = Object.fromEntries([...activity, ...more].map(({ id, label }) => [id, label])) as Record<ViewID, string>;

export const labelOf = (id: ViewID) => labels[id];

/** What leads to where the page is. The last one is the page itself. */
export function trailOf(at: Route): { label: string; to: string }[] {
  const { id, repository, tab, branch } = at;
  const trail = [{ label: labelOf(id), to: addressOf({ id }) }];
  if (repository) trail.push({ label: repository, to: addressOf({ id, repository, tab }) });
  if (branch !== undefined) trail.push({ label: branch || "No branch", to: addressOf({ id, repository, tab, branch }) });
  return trail;
}

/** Every view, and the repositories that had events. */
export function sectionsOf(at: Route, overview?: Overview): AppShellNavSection[] {
  const repositories = overview?.repositories ?? [], accounts = overview?.accounts ?? [];
  const everything = repositories.reduce<Repository>((all, { events, buckets }) => ({
    name: "", events: all.events + events,
    buckets: buckets.map((bucket, i) => ({ events: bucket.events + (all.buckets[i]?.events ?? 0), failed: bucket.failed || all.buckets[i]?.failed })),
  }), { name: "", events: 0, buckets: [] });
  const picked = at.id === "repositories" ? at.repository : undefined;
  // One that was picked stays when its last event is more than an hour old.
  const shown = picked && !repositories.some(({ name }) => name === picked) ? [...repositories, { name: picked, events: 0, buckets: [] }] : repositories;
  const short = (name: string) => accounts.length === 1 && name.startsWith(accounts[0] + "/") ? name.slice(accounts[0].length + 1) : name;
  const item = ({ id, label, icon }: Place) => ({ key: id, label, icon, to: addressOf({ id }), active: at.id === id && !picked, ...(id === "live" && { badge: <Recent {...everything} /> }) });
  return [
    { label: "Activity", items: activity.map(item) },
    { label: "Events in the last hour", items: shown.map((of) => ({ key: of.name, label: short(of.name), to: addressOf({ id: "repositories", repository: of.name }), active: of.name === picked, badge: <Recent {...of} /> })) },
    { label: "gitwatch", items: more.map(item) },
  ];
}

function Recent({ events, buckets }: Repository) {
  const top = Math.max(3, ...buckets.map((bucket) => bucket.events));
  return (
    <span className="flex items-center gap-2">
      <span className="flex h-4 items-end gap-px" aria-hidden="true">
        {buckets.map((bucket, i) => (
          <span key={i} className={`w-0.5 ${bucket.failed ? "bg-red-500" : bucket.events ? "bg-sidebar-primary" : "bg-sidebar-border"}`} style={{ height: bucket.events ? `${Math.max(20, (bucket.events / top) * 100)}%` : 1 }} />
        ))}
      </span>
      <span className="min-w-5 text-right font-mono text-xs">{events}</span>
    </span>
  );
}
