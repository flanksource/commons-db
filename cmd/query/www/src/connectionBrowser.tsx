import {
  CacheBrowser,
  EntitySurface,
  type EntityDetailBodyRenderContext,
  type EntityDetailHeaderRenderContext,
  type OperationsApiClient,
  type ResultRenderer,
} from "@flanksource/clicky-ui";
import { useQuery } from "@tanstack/react-query";
import { useMemo, useState, type ReactNode } from "react";
import {
  browserBaseUrl,
  type BrowserDescriptor,
  type ConnectionProfileActionRenderer,
} from "@flanksource/clicky-ui/profiles";
import { ConnectionInfoHeader } from "./connectionInfoHeader";
import { ConnectionQueryBrowser } from "./connectionQueryBrowser";
import { ConnectionTrace } from "./connectionTrace";
import { ConnectionOtel } from "./connectionOtel";
import { useConnectionTools, type BrowserTab } from "./connectionTools";
import { connectionProfileTargetOptions } from "./connectionProfileTarget";
import { connectionLogsSurface } from "./logsProfiles";
import { DetectedFormats } from "./detectedFormats";
import { useProfiles } from "./profilesQuery";

/** What a connection's detail page lists its generated logs profile with. */
export type ConnectionLogsView = {
  client: OperationsApiClient;
  resultRenderer: ResultRenderer;
};

export function connectionDetailBodyRenderer(
  context: EntityDetailBodyRenderContext,
  options: { renderProfileAction?: ConnectionProfileActionRenderer; logs: ConnectionLogsView },
): ReactNode {
  if (context.surfaceKey !== "connection") return context.defaultView;
  const connectionName =
    typeof context.entity?.name === "string" ? context.entity.name : context.id;
  const namespace = typeof context.entity?.namespace === "string" ? context.entity.namespace : undefined;
  return (
    <ConnectionBrowser
      key={context.id}
      id={context.id}
      connectionName={connectionName}
      namespace={namespace}
      fallback={context.defaultView}
      renderProfileAction={options.renderProfileAction}
      logs={options.logs}
    />
  );
}

export function ConnectionBrowser({
  id,
  connectionName,
  namespace,
  fallback,
  renderProfileAction,
  logs,
  tool,
}: {
  id: string;
  connectionName: string;
  namespace: string | undefined;
  fallback: ReactNode;
  renderProfileAction: ConnectionProfileActionRenderer | undefined;
  logs: ConnectionLogsView;
  /** Shows this tool alone, for a host with its own way to pick one. */
  tool?: BrowserTab;
}) {
  const baseUrl = browserBaseUrl(id);
  const descriptor = useQuery({
    queryKey: ["connection-browser", id],
    queryFn: async () => {
      const response = await fetch(baseUrl);
      if (response.status === 404) return null;
      if (!response.ok)
        throw new Error(
          (await response.text()).trim() ||
            `request failed: ${response.status}`,
        );
      return response.json() as Promise<BrowserDescriptor>;
    },
    retry: 0,
  });

  if (descriptor.isLoading) {
    return (
      <div className="rounded-xl border bg-card p-6 text-sm text-muted-foreground">
        Loading connection browser…
      </div>
    );
  }
  if (descriptor.isError) {
    return (
      <div className="rounded-xl border border-destructive/40 bg-destructive/5 p-4 text-sm text-destructive">
        {descriptor.error instanceof Error
          ? descriptor.error.message
          : "Failed to load connection browser"}
      </div>
    );
  }
  if (!descriptor.data) return fallback;
  if (descriptor.data.kind === "cache") {
    return (
      <div className="flex min-h-[32rem] flex-col gap-3">
        <div className="h-[calc(100vh-15rem)] min-h-[32rem] overflow-hidden rounded-xl border bg-card">
          <CacheBrowser baseUrl={baseUrl} />
        </div>
      </div>
    );
  }
  return (
    <ConnectionBrowserBody
      id={id}
      baseUrl={baseUrl}
      connectionName={connectionName}
      namespace={namespace}
      descriptor={descriptor.data}
      renderProfileAction={renderProfileAction}
      logs={logs}
      {...(tool ? { tool } : {})}
    />
  );
}

function ConnectionBrowserBody({
  id,
  baseUrl,
  connectionName,
  namespace,
  descriptor,
  renderProfileAction,
  logs,
  tool,
}: {
  id: string;
  baseUrl: string;
  connectionName: string;
  namespace: string | undefined;
  descriptor: BrowserDescriptor;
  renderProfileAction: ConnectionProfileActionRenderer | undefined;
  logs: ConnectionLogsView;
  tool?: BrowserTab;
}) {
  // The target the browser is pointed at, so "Build profile" starts where the
  // author left off. It is reported by the browser rather than picked here —
  // the picker lives in the browser's navigator.
  const [selectedOptions, setSelectedOptions] = useState<
    Record<string, unknown>
  >({});
  const [selectedQuery, setSelectedQuery] = useState<string>();
  const all = useConnectionTools(descriptor.provider);
  const { activeTab, tabs, selectTab } = tool ? { activeTab: tool, tabs: [tool], selectTab: all.selectTab } : all;
  return (
    <div className="flex min-w-0 flex-col gap-3">
      {tabs.includes("browser") ? (
        <ConnectionProfileAction
          connectionName={connectionName}
          descriptor={descriptor}
          selectedOptions={selectedOptions}
          query={selectedQuery ?? descriptor.defaultQuery}
          render={renderProfileAction}
        />
      ) : null}
      <ConnectionToolTabs activeTab={activeTab} tabs={tabs} onSelect={selectTab} />
      {activeTab === "logs" ? (
        <ConnectionLogs connection={{ name: connectionName, namespace }} {...logs} />
      ) : null}
      {activeTab === "browser" && !tool && descriptor.provider === "opensearch" ? (
        <DetectedFormats id={id} client={logs.client} />
      ) : null}
      {tabs.includes("browser") ? (
        <div hidden={activeTab !== "browser"}>
          <ConnectionQueryBrowser
            id={id}
            baseUrl={baseUrl}
            descriptor={descriptor}
            onOptionsChange={setSelectedOptions}
            onQueryChange={setSelectedQuery}
          />
        </div>
      ) : null}
      {activeTab === "traces" && <ConnectionOtel id={id} name={connectionName} embedded={!!tool} />}
      {tabs.includes("trace") ? (
        <div hidden={activeTab !== "trace"}>
          <ConnectionTrace id={id} defaultDatabase={initialDatabase(descriptor)} />
        </div>
      ) : null}
    </div>
  );
}

function initialDatabase({ initialOptions }: BrowserDescriptor): string | undefined {
  const database = initialOptions?.database;
  return typeof database === "string" ? database : undefined;
}

function ConnectionProfileAction({
  connectionName,
  descriptor,
  selectedOptions,
  query,
  render,
}: {
  connectionName: string;
  descriptor: BrowserDescriptor;
  selectedOptions: Record<string, unknown>;
  query: string | undefined;
  render: ConnectionProfileActionRenderer | undefined;
}) {
  const providerOptions = useMemo(
    () => connectionProfileTargetOptions(descriptor, selectedOptions),
    [descriptor, selectedOptions],
  );
  if (!descriptor.provider || !render) return null;
  const action = render({
    connectionName,
    providerType: descriptor.provider,
    ...(providerOptions ? { providerOptions } : {}),
    ...(query ? { profileQuery: query } : {}),
  });
  return action ? <div className="flex flex-wrap items-center gap-2">{action}</div> : null;
}

function ConnectionToolTabs({
  activeTab,
  tabs,
  onSelect,
}: {
  activeTab: BrowserTab;
  tabs: readonly BrowserTab[];
  onSelect: (tab: BrowserTab) => void;
}) {
  if (tabs.length < 2) return null;
  return (
    <div
      className="flex gap-1 border-b"
      role="tablist"
      aria-label="Connection tools"
    >
      {tabs.map((tab) => (
        <button
          key={tab}
          role="tab"
          aria-selected={activeTab === tab}
          className={`border-b-2 px-3 py-2 text-sm font-medium capitalize ${activeTab === tab ? "border-primary text-foreground" : "border-transparent text-muted-foreground"}`}
          onClick={() => onSelect(tab)}
        >
          {tab}
        </button>
      ))}
    </div>
  );
}

function ConnectionLogs({
  connection,
  client,
  resultRenderer,
}: ConnectionLogsView & { connection: { name: string; namespace: string | undefined } }) {
  const profiles = useProfiles();
  if (profiles.isPending) {
    return <div className="text-sm text-muted-foreground">Loading logs…</div>;
  }
  if (profiles.isError) {
    return <div role="alert" className="text-sm text-destructive">{profiles.error.message}</div>;
  }
  const surfaceKey = connectionLogsSurface(profiles.data, connection);
  if (!surfaceKey) {
    return (
      <div role="alert" className="text-sm text-destructive">
        {`No logs profile is generated for connection ${connection.namespace ? `${connection.namespace}/` : ""}${connection.name}.`}
      </div>
    );
  }
  return <EntitySurface client={client} surfaceKey={surfaceKey} resultRenderer={resultRenderer} />;
}

export function connectionDetailHeaderRenderer(
  context: EntityDetailHeaderRenderContext,
): ReactNode {
  if (context.surfaceKey !== "connection") return context.defaultHeader;
  return (
    <ConnectionInfoHeader
      id={context.id}
      icon={context.icon}
      fallbackName={context.title}
    />
  );
}
