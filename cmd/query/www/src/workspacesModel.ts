import type { ConnectionRow } from "./connectionRowsQuery";
import { effectiveProfileConnection, findConnectionRow } from "./profileConnectionFilter";
import { profileSlug, type ProfileDocument } from "./reconcileModel";

/** The route segment the data sources page answers for. */
export const SOURCES_PAGE = "sources";

export type WorkspaceTool = "logs" | "traces" | "query" | "activity" | "metrics" | "history" | "events";

/** One connection into a workspace, as `GET /connections/workspaces` lists it. */
export type WorkspaceScope = {
  connectionId: string;
  reference: string;
  label: string;
  type: string;
  database?: string;
  index?: string;
  problem?: string;
};

export type Workspace = {
  id: string;
  kind: string;
  /** Runtime icon name of the kind. */
  icon?: string;
  host: string;
  stage?: string;
  tools: WorkspaceTool[];
  toolsDiscovered: boolean;
  scopes: WorkspaceScope[];
  resolved: boolean;
  health?: string;
};

export type SavedView = { surfaceKey: string; name: string; connectionId: string };

/** What the page shows: a tool, or a saved view, read through one connection. */
export type SourceRoute =
  | {
      connectionId: string;
      tool: WorkspaceTool;
      /** The database, index or namespace the tool is pointed at. */
      within?: string;
    }
  | { connectionId: string; view: string };

/**
 * The route names a connection rather than a workspace: it is what a run needs,
 * it says which workspace it belongs to, and unlike a workspace id it does not
 * change when an unknown host is looked up.
 */
export function sourceHref(route: SourceRoute): string {
  const base = `/${SOURCES_PAGE}/${encodeURIComponent(route.connectionId)}`;
  if ("view" in route) return `${base}/view/${encodeURIComponent(route.view)}`;
  return `${base}/${route.tool}${route.within ? `/in/${encodeURIComponent(route.within)}` : ""}`;
}

const TOOLS: readonly string[] = ["logs", "traces", "query", "activity", "metrics", "history", "events"];

export function sourceRoute(pathname: string): SourceRoute | undefined {
  const [, page, connection, tool, view, name] = pathname.split("/");
  if (page !== SOURCES_PAGE || !connection || !tool) return undefined;
  const connectionId = decodeURIComponent(connection);
  if (tool === "view") return view ? { connectionId, view: decodeURIComponent(view) } : undefined;
  if (!TOOLS.includes(tool)) return undefined;
  const within = view === "in" && name ? { within: decodeURIComponent(name) } : {};
  return { connectionId, tool: tool as WorkspaceTool, ...within };
}

/** What a backend holds that its tools can be pointed at. */
export type ContentKind = "database" | "index" | "namespace";

export type WorkspaceContents = { kind: ContentKind; items: { name: string; description?: string }[] };

const CONTENT_KIND: Record<string, ContentKind> = {
  clickhouse: "database",
  kubernetes: "namespace",
  mysql: "database",
  opensearch: "index",
  postgres: "database",
  sql_server: "database",
};

const CONTENT_PLURAL: Record<ContentKind, string> = { database: "databases", index: "indexes", namespace: "namespaces" };

export const contentsNoun = (workspace: Workspace) => CONTENT_PLURAL[CONTENT_KIND[workspace.kind]!];

/** Whether the workspace's contents can be listed: its host is known, and it has some. */
export const listsContents = (workspace: Workspace) =>
  workspace.kind in CONTENT_KIND && (workspace.resolved || workspace.kind === "kubernetes");

/** The tools that can be pointed at each kind of content, the one it opens in first. */
const CONTENT_TOOLS: Record<ContentKind, readonly WorkspaceTool[]> = {
  database: ["query", "activity", "metrics", "history"],
  index: ["query", "traces"],
  namespace: ["logs", "query", "events"],
};

/** Where opening a workspace's content leads, keeping the tool being used when it can. */
export function contentRoute(
  workspace: Workspace,
  name: string,
  current: { connectionId: string; tool?: WorkspaceTool | undefined },
): SourceRoute {
  const tools = CONTENT_TOOLS[CONTENT_KIND[workspace.kind]!];
  const own = workspace.scopes.find((scope) => scope.database === name || scope.index === name);
  return {
    connectionId: own?.connectionId ?? current.connectionId,
    tool: tools.find((tool) => tool === current.tool) ?? tools[0]!,
    within: name,
  };
}

export const toolKey = (workspace: Workspace, tool: WorkspaceTool) => `${workspace.id}/${tool}`;
export const viewKey = (workspace: Workspace, surfaceKey: string) => `${workspace.id}/view/${surfaceKey}`;
export const contentKey = (workspace: Workspace, name: string) => `${workspace.id}/in/${name}`;

/** The tree node a route selects within its workspace. */
export function routeKey(workspace: Workspace | undefined, route: SourceRoute | undefined): string | undefined {
  if (!workspace || !route) return undefined;
  if ("view" in route) return viewKey(workspace, route.view);
  return route.within ? contentKey(workspace, route.within) : toolKey(workspace, route.tool);
}

export function workspaceOf(workspaces: readonly Workspace[], connectionId: string): Workspace | undefined {
  return workspaces.find((workspace) => workspace.scopes.some((scope) => scope.connectionId === connectionId));
}

/** Whether opening the workspace has something to ask its backend. */
export function needsDiscovery(workspace: Workspace): boolean {
  // A Kubernetes connection with no context names no host to look up.
  if (workspace.kind === "kubernetes") return false;
  return !workspace.resolved || (workspace.kind === "opensearch" && !workspace.toolsDiscovered);
}

const KIND_LABEL: Record<string, string> = {
  clickhouse: "ClickHouse",
  kubernetes: "Kubernetes",
  mysql: "MySQL",
  opensearch: "OpenSearch",
  postgres: "PostgreSQL",
  prometheus: "Prometheus",
  redis: "Redis",
  sql_server: "SQL Server",
  sqlite: "SQLite",
};

export const kindLabel = (kind: string) => KIND_LABEL[kind] ?? kind;

export type WorkspaceGroup = { kind: string; label: string; workspaces: Workspace[] };

/** The workspaces by connection type, in label order and keeping their own within each. */
export function workspaceGroups(workspaces: readonly Workspace[]): WorkspaceGroup[] {
  return [...new Set(workspaces.map(({ kind }) => kind))]
    .map((kind) => ({ kind, label: kindLabel(kind), workspaces: workspaces.filter((workspace) => workspace.kind === kind) }))
    .sort((a, b) => a.label.localeCompare(b.label));
}

const SCOPE_NOUN: Record<string, string> = {
  opensearch: "environment",
  sql_server: "database",
  postgres: "database",
  mysql: "database",
  clickhouse: "database",
};

export function scopeNoun(kind: string): string {
  return SCOPE_NOUN[kind] ?? "connection";
}

/** What a workspace holds: how many scopes, or the only one by name. */
export function scopeSummary({ kind, scopes }: Workspace): string {
  return scopes.length === 1 ? scopes[0]!.label : `${scopes.length} ${scopeNoun(kind)}s`;
}

/** Scope labels for a picker, told apart by connection where two share one. */
export function scopeOptions(scopes: readonly WorkspaceScope[]): Array<{ value: string; label: string }> {
  const seen = new Map<string, number>();
  for (const { label } of scopes) seen.set(label, (seen.get(label) ?? 0) + 1);
  return scopes.map((scope) => ({
    value: scope.connectionId,
    label: seen.get(scope.label)! > 1 ? scope.reference.replace("connection://", "") : scope.label,
  }));
}

const TOOL_LABEL: Record<WorkspaceTool, string> = {
  logs: "Logs",
  traces: "Traces",
  query: "Query",
  activity: "Live activity",
  metrics: "Metrics",
  history: "History",
  events: "Events",
};

export function toolLabel(tool: WorkspaceTool, kind: string): string {
  if (tool !== "query") return TOOL_LABEL[tool];
  if (kind === "kubernetes") return "Workloads";
  return kind === "redis" ? "Keys" : TOOL_LABEL.query;
}

const documentName = (document: ProfileDocument) => (typeof document.profile === "string" ? document.profile : "");

const surfaceOf = (document: ProfileDocument) => `profile-${profileSlug(documentName(document))}`;

/** Generated profiles are what the tools themselves run, not views someone saved. */
const saved = (document: ProfileDocument) => document.virtual !== true && documentName(document) !== "";

const accepts = (document: ProfileDocument, type: string) =>
  Array.isArray(document.connectionTypes) && (document.connectionTypes as string[]).includes(type);

/** Views stored against each connection, by connection id. */
export function viewsByConnection(
  profiles: readonly ProfileDocument[],
  connections: readonly ConnectionRow[],
): Map<string, SavedView[]> {
  const views = new Map<string, SavedView[]>();
  for (const document of profiles) {
    if (!saved(document)) continue;
    const reference = effectiveProfileConnection(document, profiles);
    const id = reference ? findConnectionRow(reference, connections)?.id : undefined;
    if (!id) continue;
    const view = { surfaceKey: surfaceOf(document), name: documentName(document), connectionId: id };
    views.set(id, [...(views.get(id) ?? []), view]);
  }
  return views;
}

/** The views stored against any of a workspace's connections, by name. */
export function workspaceViews(workspace: Workspace, views: ReadonlyMap<string, SavedView[]>): SavedView[] {
  return workspace.scopes
    .flatMap((scope) => views.get(scope.connectionId) ?? [])
    .sort((a, b) => a.name.localeCompare(b.name));
}

/** Every saved view that could read the scope, wherever it is stored. */
export function compatibleViews(profiles: readonly ProfileDocument[], scope: WorkspaceScope): SavedView[] {
  return profiles
    .filter((document) => saved(document) && accepts(document, scope.type))
    .map((document) => ({
      surfaceKey: surfaceOf(document),
      name: documentName(document),
      connectionId: scope.connectionId,
    }))
    .sort((a, b) => a.name.localeCompare(b.name));
}

/** The scopes the route can move to: a saved view reads only some connection types. */
export function routeScopes(
  { scopes }: Workspace,
  profiles: readonly ProfileDocument[],
  route: SourceRoute,
): WorkspaceScope[] {
  if (!("view" in route)) return scopes;
  return scopes.filter(
    (scope) =>
      scope.connectionId === route.connectionId ||
      compatibleViews(profiles, scope).some((view) => view.surfaceKey === route.view),
  );
}

/**
 * The logs profile a search cluster's Logs tool runs: one stored against this
 * workspace, else any that can read it.
 */
export function logsView(
  profiles: readonly ProfileDocument[],
  views: readonly SavedView[],
  scope: WorkspaceScope,
): SavedView | undefined {
  const candidates = compatibleViews(
    profiles.filter((document) => document.render === "logs"),
    scope,
  );
  const stored = new Set(views.map((view) => view.surfaceKey));
  return candidates.find((view) => stored.has(view.surfaceKey)) ?? candidates[0];
}
