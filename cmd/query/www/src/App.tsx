import {
  EntityExplorerApp,
  ChatLayer,
  RouterProvider,
  ThemeProvider,
  createOperationsApiClient,
  useRouter,
  type ClickySurface,
  type ResultRenderContext,
} from "@flanksource/clicky-ui";
import type { ConnectionProfileActionRenderer } from "@flanksource/clicky-ui/profiles";
import { MonacoProvider } from "@flanksource/clicky-ui/monaco";
import { mountedRoute, mountPath } from "./mount";
import { useMountedBrowserRouter } from "./mountedRouter";
import {
  DebugConsoleButton,
  DebugConsoleDock,
  withDebugFetch,
} from "@flanksource/clicky-ui/devtools";
import { ChatButton, ChatWindowManagerProvider } from "@flanksource/clicky-ui/ai";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createConnectionDashboardResultRenderer,
  useConnectionFormExtensions,
  useConnectionSchema,
} from "@flanksource/clicky-ui/connections";
import { appFormExtensions, connectionFormActions } from "./appFormExtensions";
import { connectionsApiBase, connectionsClient } from "./connectionsApi";
import { logsResultRenderer, useLogsSurfaces } from "./logsProfiles";
import { logTraceRoute, tracesProfileFor } from "./logTraceLink";
import { tracePaginationMode, tracesResultRenderer, useTraceSurfaces } from "./tracesProfiles";
import { connectionDetailBodyRenderer, connectionDetailHeaderRenderer } from "./connectionDetailRenderers";
import { getMonacoWorker } from "./monacoWorkers";
import { queryChatConfig } from "./chatWidget";
import { isQueryChatOperation } from "./chatOperations";
import { profileEditSurfaceKey } from "@flanksource/clicky-ui/profiles";
import { BuildProfileButton } from "./buildProfileAction";
import {
  EditProfileButton,
  ProfileEditorPage,
  useEditProfileMenuAction,
} from "./editProfileAction";
import { isProfileSurface } from "./profileUpdateOperation";
import { profileRowDetailsResult } from "./profileRowDetails";
import { ReconcileButton } from "./reconcileAction";
import { ReconcilePage } from "./reconcilePage";
import { reconcileSurfaceKey } from "./reconcileModel";
import { useProfileConnectionMapping } from "./profileConnectionMapping";
import { ConnectionFilter } from "./connectionFilter";
import { useConnectionRows } from "./connectionRowsQuery";
import { useConnectionSelection, useProfileSource } from "./connectionSelection";
import { surfaceLockedValues } from "./surfaceLockedValues";
import { profileConnectionSurfaceFilter } from "./profileConnectionFilter";
import { ProfileSourceCrumb } from "./profileSource";
import { RefreshButton } from "./refreshAction";
import { useProfiles } from "./profilesQuery";
import { UiDatabase } from "@flanksource/clicky-ui/icons";
import { SOURCES_PAGE, sourceRoute, workspaceOf } from "./workspacesModel";
import { WorkspacesPage } from "./workspacesPage";
import { useWorkspaces } from "./workspacesQuery";
import { useMemo } from "react";

// The Go server (query serve) exposes:
//   - the OpenAPI spec + executor under /api (entity discovery, list/get),
//   - mutations at POST/PUT/DELETE /api/v1/{connection,profile},
//   - profile execution at GET /api/v1/profile/{name}?<params>,
//   - and each resource's JSON Schema on the same endpoint via
//     `Accept: application/schema+json` (if/then connection schema, profile-setup
//     schema, and the per-profile FilterBar+columns schema).
//
// The EntityExplorerApp drives list/detail/filter UI from the OpenAPI spec. The
// schema-by-convention endpoints power the create/edit forms and the per-profile
// FilterBar; see cmd/query/README.md for the contract.
// Every request the explorer makes goes out armed at whatever the debug console
// is set to, and unarmed — with no header at all — when it is closed. The
// wrapper is applied here rather than to `window.fetch` so it captures this
// app's API traffic and not Vite's HMR socket or the chat stream.
const baseClient = createOperationsApiClient({
  baseUrl: mountPath,
  openApiPath: "/api/openapi.json",
  fetch: withDebugFetch(),
});

// EntityExplorerApp consumes both @tanstack/react-query (data fetching) and
// clicky-ui's ThemeProvider (ThemeSwitcher) from context but provides neither
// itself, so the host app owns the QueryClient and theme lifecycle.
const queryClient = new QueryClient();

// Explorer reads the logs-surface set (needs the QueryClient context) and wires
// the result renderer so `render: logs` profiles present via clicky-ui LogsTable.
function Explorer() {
	const { client, dialog } = useProfileConnectionMapping(baseClient);
  const { pathname, renderLink, navigate } = useRouter();
  const editingProfile = profileEditSurfaceKey(pathname);
  const reconcilingProfile = reconcileSurfaceKey(pathname);
  const connectionSchema = useConnectionSchema(connectionsClient);
  // Without the schema every namespace, URL and secret picker silently renders
  // as a plain input, so a service that serves none is a broken deployment.
  if (connectionSchema.data === null) {
    throw new Error(
      `GET ${connectionsApiBase}/connection served no connection JSON Schema (Accept: application/schema+json)`,
    );
  }
  const { extensions: formExtensions, error: formExtensionsError } = useConnectionFormExtensions({
    apiBase: connectionsApiBase,
    schema: connectionSchema.data,
    host: appFormExtensions,
  });
  if (formExtensionsError) throw new Error(`connection form extensions: ${formExtensionsError}`);
  const editProfileMenuAction = useEditProfileMenuAction(client);
  const profileMenuActions = (surfaceKey: string) => [editProfileMenuAction(surfaceKey)];
  const currentSurfaceKey = pathname.split("/")[1] ?? "";
  const logsSurfaces = useLogsSurfaces();
  const profileDocuments = useProfiles().data;
  const [chosenSource] = useProfileSource(currentSurfaceKey);
  // On the data sources page the route names the connection, so a trace opened
  // from a log line there is looked for on the cluster the line came from.
  const source = sourceRoute(pathname);
  const workspaces = useWorkspaces().data ?? [];
  const profileSource = source
    ? workspaceOf(workspaces, source.connectionId)?.scopes.find((scope) => scope.connectionId === source.connectionId)
        ?.reference
    : chosenSource;
  const connectionRows = useConnectionRows().data;
  const renderLogsResult = logsResultRenderer(logsSurfaces, profileMenuActions, (surfaceKey) => {
    const profiles = profileDocuments ?? [];
    const traces = tracesProfileFor(surfaceKey, profiles, { source: profileSource, connections: connectionRows ?? [] });
    if (!traces) return undefined;
    return (traceId, timestamp) => {
      const route = logTraceRoute(traces, traceId, timestamp, { profiles, connection: source ? profileSource : undefined });
      return {
        href: mountedRoute(route, mountPath),
        onClick: (event) => {
          if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
          event.preventDefault();
          event.stopPropagation();
          navigate(route);
        },
      };
    };
  });
  const traceSurfaces = useTraceSurfaces();
  const renderTracesResult = tracesResultRenderer(traceSurfaces, profileMenuActions);
  const [selectedConnections] = useConnectionSelection();
  // Until the profile documents and connections arrive there is nothing to
  // match against, so the sidebar lists everything rather than flashing empty.
  const surfaceFilter = useMemo(() => {
    const matches =
      profileDocuments && connectionRows
        ? profileConnectionSurfaceFilter({
            profiles: profileDocuments,
            connections: connectionRows,
            selected: selectedConnections,
          })
        : () => true;
    // Each saved view is listed under the hosts it reads; Profiles lists them all.
    return (surface: ClickySurface) => !isProfileSurface(surface.key) && matches(surface);
  }, [profileDocuments, connectionRows, selectedConnections]);
  const renderConnectionDashboard = createConnectionDashboardResultRenderer({
    apiBase: connectionsApiBase,
    renderConnectionLink: (connection, link) =>
      renderLink({ ...link, to: `/connection/${encodeURIComponent(connection.id)}` }),
  });
  const renderResult = (context: ResultRenderContext) => {
    const connectionResult = renderConnectionDashboard(context);
    if (connectionResult !== context.defaultView) return connectionResult;
    const traceResult = renderTracesResult(context);
    const defaultResult = traceResult === context.defaultView ? renderLogsResult(context) : traceResult;
    const result =
      defaultResult === context.defaultView && isProfileSurface(context.surfaceKey)
        ? profileRowDetailsResult(context, client, context.surfaceKey!, profileMenuActions(context.surfaceKey!))
        : defaultResult;
    // A profile's own controls live in the top bar (edit beside the title,
    // reconcile with the shell actions) and the table menu, not in a row here.
    const action =
      context.surfaceKey === "profiles" ? <BuildProfileButton client={client} /> : null;
    if (!action) return result;
    return (
      <div className="flex h-full min-h-0 flex-col gap-4">
        <div className="flex shrink-0 flex-wrap items-center gap-2">
          {action}
        </div>
        <div className="flex min-h-0 flex-1 flex-col">{result}</div>
      </div>
    );
  };
  const renderProfileAction = (
    { connectionName, providerType, providerOptions, profileQuery }: Parameters<ConnectionProfileActionRenderer>[0],
    label?: string,
  ) => (
    <BuildProfileButton
      {...(label ? { label } : {})}
      client={client}
      connectionName={connectionName}
      providerType={providerType}
      {...(providerOptions ? { providerOptions } : {})}
      {...(profileQuery ? { profileQuery } : {})}
    />
  );
  return (
    <>
      {editingProfile ? (
        <ProfileEditorPage client={client} surfaceKey={editingProfile} />
      ) : reconcilingProfile ? (
        <ReconcilePage client={client} surfaceKey={reconcilingProfile} />
      ) : (
        <EntityExplorerApp
          client={client}
          pages={[
            {
              key: SOURCES_PAGE,
              label: "Data sources",
              icon: UiDatabase,
              render: () => (
                <WorkspacesPage
                  client={client}
                  resultRenderer={renderResult}
                  paginationMode={tracePaginationMode(traceSurfaces)}
                  renderProfileAction={(context) => renderProfileAction(context, "Save as view")}
                />
              ),
            },
          ]}
          actions={
            <>
              {isProfileSurface(currentSurfaceKey) ? (
                <ReconcileButton client={client} surfaceKey={currentSurfaceKey} />
              ) : null}
              {currentSurfaceKey === SOURCES_PAGE ? null : <ConnectionFilter />}
              <DebugConsoleButton />
              <ChatButton label="Open query assistant" />
            </>
          }
          surfaceFilter={surfaceFilter}
          surfaceLockedValues={(surfaceKey) =>
            surfaceLockedValues({ surfaceKey, selected: selectedConnections, source: profileSource })
          }
          surfaceTitleActions={(surfaceKey) =>
            isProfileSurface(surfaceKey) ? (
              <>
                <EditProfileButton client={client} surfaceKey={surfaceKey} />
                <ProfileSourceCrumb surfaceKey={surfaceKey} />
                <RefreshButton />
              </>
            ) : null
          }
          formExtensions={formExtensions}
          formActions={connectionFormActions}
          surfaceActionLabels={{
            connection: { create: "Add Connection", update: "Edit" },
            // The wizard beside it is the way in; this is the whole schema at once.
            profiles: { create: "New from Form" },
          }}
          resultRenderer={renderResult}
          surfacePaginationMode={tracePaginationMode(traceSurfaces)}
          entityDetailBodyRenderer={(context) =>
            connectionDetailBodyRenderer(context, {
              renderProfileAction: (context) => renderProfileAction(context),
              logs: { client, resultRenderer: renderResult },
            })
          }
          entityDetailHeaderRenderer={connectionDetailHeaderRenderer}
        />
      )}
      <ChatLayer
        client={client}
        operationFilter={isQueryChatOperation}
        {...queryChatConfig}
      />
      {dialog}
    </>
  );
}

export function App() {
  const router = useMountedBrowserRouter();
  return (
    <QueryClientProvider client={queryClient}>
      <ThemeProvider>
        <MonacoProvider getWorker={getMonacoWorker}>
          <RouterProvider adapter={router}>
            <ChatWindowManagerProvider storageId="query-chat">
              {/* The dock is a flex sibling that shrinks the page rather than an
                  overlay, and it is mounted outside the router branch, so an
                  open console survives navigation onto the takeover pages
                  (profile editor, reconcile) that bypass the app shell. Its
                  trigger is navbar chrome and lives in EntityExplorerApp's
                  actions slot, so opening the console does start from the
                  explorer. */}
              <div
                className="flex min-h-0 flex-col overflow-hidden"
                style={{ height: "100dvh" }}
              >
                <div className="min-h-0 flex-1 overflow-hidden">
                  <Explorer />
                </div>
                <DebugConsoleDock />
              </div>
            </ChatWindowManagerProvider>
          </RouterProvider>
        </MonacoProvider>
      </ThemeProvider>
    </QueryClientProvider>
  );
}
