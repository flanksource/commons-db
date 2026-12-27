import {
  Button,
  DropdownMenu,
  EntitySurface,
  Select,
  Workspace as WorkspaceLayout,
  useRouter,
  type OperationsApiClient,
  type ResultRenderer,
} from "@flanksource/clicky-ui";
import type { ConnectionProfileActionRenderer } from "@flanksource/clicky-ui/profiles";
import { UiDatabase } from "@flanksource/clicky-ui/icons";
import { useMemo } from "react";
import { ConnectionBrowser } from "./connectionBrowser";
import { useConnectionRows } from "./connectionRowsQuery";
import { offerQuery } from "./connectionQueryStart";
import type { BrowserTab } from "./connectionTools";
import { DetectedFormats } from "./detectedFormats";
import { useProfiles } from "./profilesQuery";
import { EventsTool, HistoryTool, MetricsTool } from "./recordingTools";
import type { ProfileDocument } from "./reconcileModel";
import { SourceBreadcrumb } from "./sourceBreadcrumb";
import { CONNECTION_OVERRIDE_PARAM } from "./surfaceLockedValues";
import {
  compatibleViews,
  contentRoute,
  logsView,
  needsDiscovery,
  routeKey,
  routeScopes,
  scopeNoun,
  scopeOptions,
  sourceHref,
  sourceRoute,
  toolLabel,
  viewsByConnection,
  workspaceOf,
  workspaceViews,
  type SavedView,
  type SourceRoute,
  type Workspace,
  type WorkspaceScope,
  type WorkspaceTool,
} from "./workspacesModel";
import { useDiscoverWorkspaces, useWorkspaces } from "./workspacesQuery";
import { WorkspacesTree } from "./workspacesTree";

/** How the page renders what it embeds: the explorer's own views. */
export type SourceRendering = {
  client: OperationsApiClient;
  resultRenderer: ResultRenderer;
  paginationMode: (surfaceKey: string) => "paged" | undefined;
  renderProfileAction: ConnectionProfileActionRenderer;
};

/** Every server and cluster by host name, with its tools and saved views. */
export function WorkspacesPage(rendering: SourceRendering) {
  const { pathname } = useRouter();
  const workspaces = useWorkspaces();
  const discover = useDiscoverWorkspaces();
  const { data: profiles = [] } = useProfiles();
  const { data: connections = [] } = useConnectionRows();
  const views = useMemo(() => viewsByConnection(profiles, connections), [profiles, connections]);
  const route = sourceRoute(pathname);
  const workspace = route && workspaceOf(workspaces.data ?? [], route.connectionId);
  const scope = workspace?.scopes.find((item) => item.connectionId === route!.connectionId);
  const openView =
    route && "view" in route && scope
      ? compatibleViews(profiles, scope).find((view) => view.surfaceKey === route.view)
      : undefined;

  return (
    <WorkspaceLayout
      className="h-full"
      storageKey="query:sources:layout"
      panes={[
        {
          id: "sources",
          label: "Data sources",
          icon: <UiDatabase />,
          location: "left",
          width: 320,
          content: (
            <SourcesPane
              workspaces={workspaces}
              discover={discover}
              views={views}
              openView={openView}
              route={route}
              workspace={workspace}
            />
          ),
        },
        {
          id: "tool",
          label: "Tool",
          location: "center",
          showHeader: false,
          collapsible: false,
          content:
            route && workspace && scope ? (
              <SourceView
                // One environment's search, open trace and unsaved query are not another's.
                key={pathname}
                workspace={workspace}
                scope={scope}
                route={route}
                openView={openView}
                profiles={profiles}
                views={workspaceViews(workspace, views)}
                rendering={rendering}
              />
            ) : (
              <p className="p-6 text-sm text-muted-foreground">
                {route && workspaces.isSuccess
                  ? "This connection no longer exists. Pick another data source."
                  : "Open a data source, then pick Logs, Traces, Query or a saved view."}
              </p>
            ),
        },
      ]}
    />
  );
}

type SourcesPaneProps = {
  workspaces: ReturnType<typeof useWorkspaces>;
  discover: ReturnType<typeof useDiscoverWorkspaces>;
  views: ReadonlyMap<string, SavedView[]>;
  openView: SavedView | undefined;
  route: SourceRoute | undefined;
  /** The workspace the route's connection belongs to. */
  workspace: Workspace | undefined;
};

function SourcesPane({ workspaces, discover, views, openView, route, workspace }: SourcesPaneProps) {
  const { navigate } = useRouter();
  const pending = useMemo(
    () => new Set(discover.isPending ? discover.variables.ids : []),
    [discover.isPending, discover.variables],
  );
  const all = workspaces.data ?? [];
  const unknown = all.filter((item) => !item.resolved && needsDiscovery(item));
  const error = workspaces.error ?? discover.error;

  /** Stay on the environment being read when moving within its host. */
  const connectionIn = (target: Workspace) =>
    target.id === workspace?.id ? route!.connectionId : target.scopes[0]!.connectionId;

  return (
    <div className="h-full overflow-auto">
      {error ? <p role="alert" className="p-3 text-sm text-destructive">{error.message}</p> : null}
      {unknown.length > 0 ? (
        <div className="px-2 pt-2">
          <Button
            size="sm"
            variant="outline"
            className="w-full"
            disabled={discover.isPending}
            title="Reads each host name from its connection's secret. No password is read."
            onClick={() =>
              discover.mutate({ ids: unknown.flatMap((item) => item.scopes.map((s) => s.connectionId)) })
            }
          >
            {discover.isPending ? "Looking up…" : `Look up ${unknown.length} unknown hosts`}
          </Button>
        </div>
      ) : null}
      {workspaces.isPending ? (
        <p role="status" className="p-3 text-sm text-muted-foreground">Loading data sources…</p>
      ) : (
        <WorkspacesTree
          workspaces={all}
          views={views}
          openView={openView}
          selectedKey={routeKey(workspace, route)}
          selectedConnection={route?.connectionId}
          pending={pending}
          connectionIn={connectionIn}
          onSelect={(node) => {
            if (node.type === "content")
              navigate(
                sourceHref(
                  contentRoute(node.workspace, node.name, {
                    connectionId: connectionIn(node.workspace),
                    tool: route && "tool" in route && node.workspace.id === workspace?.id ? route.tool : undefined,
                  }),
                ),
              );
            if (node.type === "tool")
              navigate(sourceHref({ connectionId: connectionIn(node.workspace), tool: node.tool }));
            if (node.type === "view")
              navigate(sourceHref({ connectionId: node.view.connectionId, view: node.view.surfaceKey }));
          }}
          onOpen={(opened) => {
            if (needsDiscovery(opened) && !discover.isPending)
              discover.mutate({ ids: opened.scopes.map((item) => item.connectionId) });
          }}
        />
      )}
    </div>
  );
}

type SourceViewProps = {
  workspace: Workspace;
  scope: WorkspaceScope;
  route: SourceRoute;
  openView: SavedView | undefined;
  profiles: readonly ProfileDocument[];
  /** The views stored in this workspace. */
  views: SavedView[];
  rendering: SourceRendering;
};

function SourceView({ workspace, scope, route, openView, profiles, views, rendering }: SourceViewProps) {
  const { navigate } = useRouter();
  const viewing = "view" in route;
  const title = viewing
    ? (openView?.name ?? route.view)
    : [route.within, toolLabel(route.tool, workspace.kind)].filter(Boolean).join(" · ");
  const others = compatibleViews(profiles, scope).filter(
    (view) => !viewing || view.surfaceKey !== route.view,
  );
  const scopes = routeScopes(workspace, profiles, route);
  const scoped = scopes.length > 1;
  const host = workspace.stage ? `${workspace.host}, ${workspace.stage}` : workspace.host;
  // The workspace floats its own buttons over the first 2.25rem on the right.
  return (
    <div className="flex h-full min-h-0 flex-col gap-3 px-4 pb-2 pt-9">
      <SourceBreadcrumb
        host={host}
        title={title}
        actions={
          scoped || others.length > 0 ? (
            <>
              {scoped ? (
                <label title={scopeNoun(workspace.kind)}>
                  <span className="sr-only capitalize">{scopeNoun(workspace.kind)}</span>
                  <Select
                    className="w-40"
                    value={scope.connectionId}
                    options={scopeOptions(scopes)}
                    onChange={(event) => navigate(sourceHref({ ...route, connectionId: event.target.value }))}
                  />
                </label>
              ) : null}
              {others.length > 0 ? (
                <DropdownMenu
                  label="Open a saved view"
                  items={others.map((view) => ({
                    label: view.name,
                    onSelect: () => navigate(sourceHref({ connectionId: scope.connectionId, view: view.surfaceKey })),
                  }))}
                />
              ) : null}
            </>
          ) : null
        }
      >
        <div className="flex min-h-0 flex-1 flex-col overflow-auto">
          {viewing ? (
            <PinnedSurface surfaceKey={route.view} scope={scope} rendering={rendering} />
          ) : (
            <ToolView tool={route.tool} within={route.within} workspace={workspace} scope={scope} profiles={profiles} views={views} rendering={rendering} />
          )}
        </div>
      </SourceBreadcrumb>
    </div>
  );
}

function PinnedSurface({ surfaceKey, scope, rendering }: { surfaceKey: string; scope: WorkspaceScope; rendering: SourceRendering }) {
  const paginationMode = rendering.paginationMode(surfaceKey);
  return (
    <EntitySurface
      client={rendering.client}
      surfaceKey={surfaceKey}
      resultRenderer={rendering.resultRenderer}
      lockedValues={useMemo(() => ({ [CONNECTION_OVERRIDE_PARAM]: scope.reference }), [scope.reference])}
      {...(paginationMode ? { paginationMode } : {})}
    />
  );
}

/** Tools that read what the server recorded of a data source. */
const RECORDING_TOOL = { metrics: MetricsTool, history: HistoryTool, events: EventsTool };

const TOOL_TAB: Record<Exclude<WorkspaceTool, keyof typeof RECORDING_TOOL>, BrowserTab> = {
  logs: "logs",
  traces: "traces",
  query: "browser",
  activity: "trace",
};

function ToolView({
  tool,
  within,
  workspace,
  scope,
  profiles,
  views,
  rendering,
}: Pick<SourceViewProps, "workspace" | "scope" | "profiles" | "views" | "rendering"> & {
  tool: WorkspaceTool;
  within: string | undefined;
}) {
  const { navigate } = useRouter();
  // A Kubernetes connection has a logs profile generated for it; a search
  // cluster's logs are read through one someone saved.
  if (tool === "logs" && workspace.kind === "opensearch") {
    const logs = logsView(profiles, views, scope);
    if (logs) return <PinnedSurface surfaceKey={logs.surfaceKey} scope={scope} rendering={rendering} />;
    return (
      <div className="space-y-3">
        <p className="text-sm">No saved view reads logs yet. Create one from a format this cluster holds.</p>
        <DetectedFormats
          id={scope.connectionId}
          client={rendering.client}
          tracesPath={sourceHref({ connectionId: scope.connectionId, tool: "traces" })}
        />
      </div>
    );
  }
  if (tool === "metrics" || tool === "history" || tool === "events") {
    const Tool = RECORDING_TOOL[tool];
    return <Tool connectionId={scope.connectionId} within={within} />;
  }
  const [namespace, name] = splitReference(scope.reference);
  return (
    <ConnectionBrowser
      id={scope.connectionId}
      connectionName={name}
      namespace={namespace}
      fallback={<p className="text-sm text-muted-foreground">This connection has no {toolLabel(tool, workspace.kind).toLowerCase()} view.</p>}
      renderProfileAction={rendering.renderProfileAction}
      logs={{ client: rendering.client, resultRenderer: rendering.resultRenderer }}
      tool={TOOL_TAB[tool]}
      {...(within ? { within } : {})}
      onDatabaseChange={(database) => navigate(sourceHref({ connectionId: scope.connectionId, tool, within: database }))}
      onOpenQuery={(query, database) => {
        offerQuery(scope.connectionId, { query, ...(database ? { database } : {}) });
        navigate(sourceHref({ connectionId: scope.connectionId, tool: "query", ...(database ? { within: database } : {}) }));
      }}
    />
  );
}

function splitReference(reference: string): [string | undefined, string] {
  const path = reference.replace("connection://", "");
  const slash = path.indexOf("/");
  return slash < 0 ? [undefined, path] : [path.slice(0, slash), path.slice(slash + 1)];
}
