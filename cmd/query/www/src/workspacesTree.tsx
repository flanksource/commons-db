import { Badge, Button, Icon, Tree } from "@flanksource/clicky-ui";
import {
  UiActivity,
  UiChartLineUp,
  UiCollapseAll,
  UiDatabase,
  UiEvent,
  UiExpandAll,
  UiHistory,
  UiListTree,
  UiLoader,
  UiNamespace,
  UiRoute,
  UiSqlQuery,
  UiStar,
  UiTable,
  UiWarningTriangle,
} from "@flanksource/clicky-ui/icons";
import { ConnectionTypeIcon } from "@flanksource/clicky-ui/connections";
import { useEffect, useRef, useState } from "react";
import {
  contentsNoun,
  listsContents,
  scopeSummary,
  contentKey,
  toolKey,
  toolLabel,
  viewKey,
  workspaceGroups,
  workspaceViews,
  type ContentKind,
  type SavedView,
  type Workspace,
  type WorkspaceGroup,
  type WorkspaceTool,
} from "./workspacesModel";
import { useWorkspaceContents } from "./workspacesQuery";

const TOOL_ICON = { logs: UiListTree, traces: UiRoute, query: UiSqlQuery, activity: UiActivity, metrics: UiChartLineUp, history: UiHistory, events: UiEvent };

const CONTENT_ICON: Record<ContentKind, typeof UiDatabase> = { database: UiDatabase, index: UiTable, namespace: UiNamespace };

/** How many of a host's databases, indexes or namespaces are listed before asking for the rest. */
const CONTENTS_SHOWN = 15;

const ICON_COLOR = {
  logs: "text-sky-600 dark:text-sky-400",
  traces: "text-violet-600 dark:text-violet-400",
  query: "",
  activity: "text-emerald-600 dark:text-emerald-400",
  metrics: "text-blue-600 dark:text-blue-400",
  history: "text-muted-foreground",
  events: "text-orange-600 dark:text-orange-400",
  view: "text-amber-500 dark:text-amber-400",
};

export type SourceNode =
  | { type: "group"; key: string; group: WorkspaceGroup }
  | { type: "host"; key: string; workspace: Workspace }
  | { type: "tool"; key: string; workspace: Workspace; tool: WorkspaceTool }
  | { type: "view"; key: string; workspace: Workspace; view: SavedView }
  | { type: "content"; key: string; workspace: Workspace; kind: ContentKind; name: string; description?: string }
  | { type: "more"; key: string; workspace: Workspace; hidden: number }
  | { type: "failed"; key: string; workspace: Workspace; error: string; retry: () => void };

function nodeLabel(node: SourceNode): string {
  if (node.type === "group") return node.group.label;
  if (node.type === "host") return node.workspace.host;
  if (node.type === "tool") return toolLabel(node.tool, node.workspace.kind);
  if (node.type === "view") return node.view.name;
  if (node.type === "content") return node.name;
  if (node.type === "more") return `${node.hidden} more ${contentsNoun(node.workspace)}`;
  return `Could not list ${contentsNoun(node.workspace)}. Retry`;
}

function searchText(node: SourceNode): string {
  if (node.type !== "host") return nodeLabel(node);
  const { host, stage, scopes } = node.workspace;
  return [host, stage, ...scopes.map((scope) => `${scope.reference} ${scope.database ?? ""}`)].join(" ");
}

type WorkspacesTreeProps = {
  workspaces: readonly Workspace[];
  views: ReadonlyMap<string, SavedView[]>;
  /** A view open now that is not stored here, listed while it is open. */
  openView: SavedView | undefined;
  selectedKey: string | undefined;
  selectedConnection: string | undefined;
  /** Connections being looked up. */
  pending: ReadonlySet<string>;
  /** The connection a workspace is read through. */
  connectionIn: (workspace: Workspace) => string;
  onSelect: (node: SourceNode) => void;
  onOpen: (workspace: Workspace) => void;
};

/**
 * Hosts under their connection type, with their tools, saved views and what they
 * hold directly under them.
 */
export function WorkspacesTree({
  workspaces,
  views,
  openView,
  selectedKey,
  selectedConnection,
  pending,
  connectionIn,
  onSelect,
  onOpen,
}: WorkspacesTreeProps) {
  // By connection, not by workspace: looking a host up can fold a workspace
  // into another, and the one it lands in should then be the open one.
  const [open, setOpen] = useState<ReadonlySet<string>>(() => new Set(selectedConnection ? [selectedConnection] : []));
  // Reopen the host on navigation while still allowing it to be collapsed manually.
  const [selection, setSelection] = useState({ selectedConnection, selectedKey });
  if (selection.selectedConnection !== selectedConnection || selection.selectedKey !== selectedKey) {
    setSelection({ selectedConnection, selectedKey });
    if (selectedConnection && selectedKey && !open.has(selectedConnection)) {
      setOpen(new Set(open).add(selectedConnection));
    }
  }
  const isOpen = ({ scopes }: Workspace) => scopes.some((scope) => open.has(scope.connectionId));

  const [closedKinds, setClosedKinds] = useState<ReadonlySet<string>>(new Set());
  const groups = workspaceGroups(workspaces);

  // Asked for once a host is open, since listing them contacts it.
  const listings = useWorkspaceContents(
    workspaces.filter((workspace) => isOpen(workspace) && listsContents(workspace)).map(connectionIn),
  );
  const [listedWhole, setListedWhole] = useState<ReadonlySet<string>>(new Set());
  const [search, setSearch] = useState("");
  const contents = (workspace: Workspace): SourceNode[] => {
    const listing = listings.get(connectionIn(workspace));
    if (!listing) return [];
    if (listing.error)
      return [{ type: "failed", key: `${workspace.id}/failed`, workspace, error: listing.error.message, retry: listing.retry }];
    const { kind, items } = listing.contents ?? { kind: "database" as const, items: [] };
    // A search reaches those not shown, and the open one is always shown.
    const shown =
      search.trim() || listedWhole.has(workspace.id) || items.length <= CONTENTS_SHOWN + 1
        ? items
        : items.filter(({ name }, index) => index < CONTENTS_SHOWN || contentKey(workspace, name) === selectedKey);
    const nodes: SourceNode[] = shown.map((item) => ({ type: "content", key: contentKey(workspace, item.name), workspace, kind, ...item }));
    const hidden = items.length - shown.length;
    return hidden > 0 ? [...nodes, { type: "more", key: `${workspace.id}/more`, workspace, hidden }] : nodes;
  };

  const children = (node: SourceNode): SourceNode[] | undefined => {
    if (node.type === "group")
      return node.group.workspaces.map((workspace) => ({ type: "host", key: workspace.id, workspace }));
    if (node.type !== "host") return undefined;
    const { workspace } = node;
    const stored = workspaceViews(workspace, views);
    const visiting =
      openView &&
      workspace.scopes.some((scope) => scope.connectionId === openView.connectionId) &&
      !stored.some((view) => view.surfaceKey === openView.surfaceKey)
        ? [openView]
        : [];
    return [
      ...workspace.tools.map((tool) => ({ type: "tool" as const, key: toolKey(workspace, tool), workspace, tool })),
      ...[...stored, ...visiting].map((view) => ({
        type: "view" as const,
        key: viewKey(workspace, view.surfaceKey),
        workspace,
        view,
      })),
      ...contents(workspace),
    ];
  };
  const roots = groups.map((group) => ({ type: "group" as const, key: `kind/${group.kind}`, group }));
  const selected = selectedKey
    ? (roots.flatMap((root) => children(root) ?? []).flatMap((host) => children(host) ?? []).find((node) => node.key === selectedKey) ?? null)
    : null;

  // A link straight to a tool opens a host that may be far down the list.
  const tree = useRef<HTMLDivElement>(null);
  const shownKey = selected && "workspace" in selected && isOpen(selected.workspace) ? selected.key : undefined;
  useEffect(() => {
    if (shownKey) tree.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: "nearest" });
  }, [shownKey]);

  return (
    <div ref={tree}>
    <Tree<SourceNode>
      ariaLabel="Data sources"
      className="p-2"
      roots={roots}
      getChildren={children}
      getKey={(node) => node.key}
      getAriaLabel={nodeLabel}
      getSearchText={searchText}
      showSearch
      searchLabel="Filter by host, environment or view"
      searchQuery={search}
      onSearchQueryChange={setSearch}
      // The tree's own controls would open every host too, and opening one looks it up.
      showControls={false}
      actions={
        <>
          <Button size="icon" variant="ghost" className="size-6" aria-label="Expand all types" title="Expand all types" onClick={() => setClosedKinds(new Set())}>
            <Icon icon={UiExpandAll} className="text-sm" />
          </Button>
          <Button size="icon" variant="ghost" className="size-6" aria-label="Collapse all types" title="Collapse all types" onClick={() => setClosedKinds(new Set(groups.map(({ kind }) => kind)))}>
            <Icon icon={UiCollapseAll} className="text-sm" />
          </Button>
        </>
      }
      indentChildren={(node) => node.type !== "group"}
      getExpanded={(node) => (node.type === "group" ? !closedKinds.has(node.group.kind) : node.type === "host" && isOpen(node.workspace))}
      onExpandedChange={(node, expanded) => {
        if (node.type === "group") {
          setClosedKinds((current) => {
            const next = new Set(current);
            if (expanded) next.delete(node.group.kind);
            else next.add(node.group.kind);
            return next;
          });
        }
        if (node.type !== "host") return;
        const ids = node.workspace.scopes.map((scope) => scope.connectionId);
        setOpen((current) => {
          const next = new Set(current);
          for (const id of ids) next.delete(id);
          if (expanded) next.add(ids[0]!);
          return next;
        });
        if (expanded) onOpen(node.workspace);
      }}
      selected={selected}
      onSelect={(node) => {
        if (node.type === "tool" || node.type === "view" || node.type === "content") onSelect(node);
        if (node.type === "more") setListedWhole((current) => new Set(current).add(node.workspace.id));
        if (node.type === "failed") node.retry();
      }}
      renderRow={({ node }) =>
        node.type === "group" ? (
          <span className="flex min-w-0 flex-1 items-center gap-2 text-xs font-semibold text-muted-foreground">
            <ConnectionTypeIcon type={node.group.kind} icon={node.group.workspaces[0]?.icon} className="size-4 shrink-0" />
            <span className="min-w-0 flex-1 truncate">{node.group.label}</span>
            <span className="font-normal tabular-nums">{node.group.workspaces.length}</span>
          </span>
        ) : node.type === "host" ? (
          <HostRow
            workspace={node.workspace}
            pending={
              node.workspace.scopes.some((scope) => pending.has(scope.connectionId)) ||
              listings.get(connectionIn(node.workspace))?.loading === true
            }
          />
        ) : node.type === "more" ? (
          <span className="pl-6 text-xs text-muted-foreground">… {nodeLabel(node)}</span>
        ) : node.type === "failed" ? (
          <span className="flex min-w-0 items-center gap-2 text-xs text-muted-foreground" title={node.error}>
            <Icon icon={UiWarningTriangle} className="size-4 shrink-0 text-amber-600 dark:text-amber-400" />
            <span className="truncate">{nodeLabel(node)}</span>
          </span>
        ) : node.type === "content" ? (
          <span className="flex min-w-0 flex-1 items-center gap-2 text-sm">
            <Icon icon={CONTENT_ICON[node.kind]} className="size-4 shrink-0 text-muted-foreground" />
            <span className="min-w-0 flex-1 truncate" title={node.name}>{node.name}</span>
            {node.description ? <span className="shrink-0 text-xs text-muted-foreground">{node.description}</span> : null}
          </span>
        ) : (
          <span className="flex min-w-0 items-center gap-2 text-sm">
            <Icon
              icon={node.type === "tool" ? TOOL_ICON[node.tool] : UiStar}
              className={`size-4 shrink-0 ${ICON_COLOR[node.type === "tool" ? node.tool : "view"]}`}
            />
            <span className="truncate" title={nodeLabel(node)}>
              {nodeLabel(node)}
            </span>
          </span>
        )
      }
    />
    </div>
  );
}

function stageTone(stage: string) {
  return /^prod/i.test(stage) ? "danger" : "info";
}

function HostRow({ workspace, pending }: { workspace: Workspace; pending: boolean }) {
  const failure = workspace.scopes.find((scope) => scope.problem)?.problem;
  const problem = failure
    ? `Lookup failed: ${failure}`
    : workspace.health === "unreachable"
      ? "Offline"
      : !workspace.resolved && workspace.kind !== "kubernetes"
        ? "Host unknown"
        : undefined;
  const scopes = scopeSummary(workspace);
  return (
    <span className="flex min-w-0 flex-1 items-center gap-2 text-sm">
      <ConnectionTypeIcon type={workspace.kind} icon={workspace.icon} className="size-4 shrink-0" />
      <span className="min-w-0 flex-1 truncate font-medium" title={workspace.host}>{workspace.host}</span>
      {pending ? (
        <span role="img" aria-label="Looking up…" title="Looking up…" className="shrink-0">
          <Icon icon={UiLoader} className="size-3.5 animate-spin text-muted-foreground" />
        </span>
      ) : problem ? (
        <span role="img" aria-label={problem} title={problem} className="shrink-0">
          <Icon icon={UiWarningTriangle} className="size-3.5 text-amber-600 dark:text-amber-400" />
        </span>
      ) : null}
      <span className="max-w-20 shrink-0 truncate text-xs text-muted-foreground" title={scopes}>{scopes}</span>
      {workspace.stage ? (
        <span className="shrink-0">
          <Badge size="xs" tone={stageTone(workspace.stage)}>{workspace.stage}</Badge>
        </span>
      ) : null}
    </span>
  );
}
