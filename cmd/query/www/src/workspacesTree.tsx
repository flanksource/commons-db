import { Badge, Icon, Tree } from "@flanksource/clicky-ui";
import {
  UiActivity,
  UiDatabase,
  UiListTree,
  UiLogoKubernetes,
  UiLogoMssql,
  UiLogoOpensearch,
  UiLogoPostgres,
  UiRoute,
  UiSqlQuery,
  UiStar,
} from "@flanksource/clicky-ui/icons";
import { useEffect, useRef, useState } from "react";
import {
  scopeSummary,
  toolKey,
  toolLabel,
  viewKey,
  workspaceViews,
  type SavedView,
  type Workspace,
  type WorkspaceTool,
} from "./workspacesModel";

const KIND_ICON: Record<string, typeof UiDatabase> = {
  kubernetes: UiLogoKubernetes,
  opensearch: UiLogoOpensearch,
  postgres: UiLogoPostgres,
  sql_server: UiLogoMssql,
};

const TOOL_ICON = { logs: UiListTree, traces: UiRoute, query: UiSqlQuery, activity: UiActivity };

export type SourceNode =
  | { type: "host"; key: string; workspace: Workspace }
  | { type: "tool"; key: string; workspace: Workspace; tool: WorkspaceTool }
  | { type: "view"; key: string; workspace: Workspace; view: SavedView };

function nodeLabel(node: SourceNode): string {
  if (node.type === "host") return node.workspace.host;
  return node.type === "tool" ? toolLabel(node.tool, node.workspace.kind) : node.view.name;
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
  onSelect: (node: SourceNode) => void;
  onOpen: (workspace: Workspace) => void;
};

/** Hosts, with their tools and saved views directly under them. */
export function WorkspacesTree({
  workspaces,
  views,
  openView,
  selectedKey,
  selectedConnection,
  pending,
  onSelect,
  onOpen,
}: WorkspacesTreeProps) {
  // By connection, not by workspace: looking a host up can fold a workspace
  // into another, and the one it lands in should then be the open one.
  const [open, setOpen] = useState<ReadonlySet<string>>(() => new Set(selectedConnection ? [selectedConnection] : []));
  const isOpen = ({ scopes }: Workspace) => scopes.some((scope) => open.has(scope.connectionId));

  const children = (node: SourceNode): SourceNode[] | undefined => {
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
    ];
  };
  const roots = workspaces.map((workspace) => ({ type: "host" as const, key: workspace.id, workspace }));
  const selected = selectedKey
    ? (roots.flatMap((root) => children(root) ?? []).find((node) => node.key === selectedKey) ?? null)
    : null;

  // Going back to a tool shows it, also under a host that was closed since.
  useEffect(() => {
    if (selectedConnection && selectedKey) setOpen((current) => new Set(current).add(selectedConnection));
  }, [selectedConnection, selectedKey]);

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
      showControls={false}
      getExpanded={(node) => node.type === "host" && isOpen(node.workspace)}
      onExpandedChange={(node, expanded) => {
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
        if (node.type !== "host") onSelect(node);
      }}
      renderRow={({ node }) =>
        node.type === "host" ? (
          <HostRow
            workspace={node.workspace}
            pending={node.workspace.scopes.some((scope) => pending.has(scope.connectionId))}
          />
        ) : (
          <span className="flex min-w-0 items-center gap-2 text-sm">
            <Icon
              icon={node.type === "tool" ? TOOL_ICON[node.tool] : UiStar}
              className="size-4 shrink-0 text-muted-foreground"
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
  const problem = workspace.scopes.find((scope) => scope.problem)?.problem;
  return (
    <span className="flex min-w-0 flex-col gap-1 py-1">
      <span className="flex min-w-0 items-center gap-2 text-sm font-medium" title={workspace.host}>
        <Icon icon={KIND_ICON[workspace.kind] ?? UiDatabase} className="size-4 shrink-0" />
        <span className="truncate">{workspace.host}</span>
      </span>
      <span className="flex min-w-0 flex-wrap gap-1 pl-6">
        {workspace.stage ? <Badge size="xs" tone={stageTone(workspace.stage)}>{workspace.stage}</Badge> : null}
        <Badge size="xs" variant="outline">{scopeSummary(workspace)}</Badge>
        {pending ? (
          <Badge size="xs">Looking up…</Badge>
        ) : problem ? (
          <span title={problem}>
            <Badge size="xs" tone="warning">Lookup failed</Badge>
          </span>
        ) : !workspace.resolved && workspace.kind !== "kubernetes" ? (
          <Badge size="xs">Host unknown</Badge>
        ) : null}
        {workspace.health === "unreachable" ? <Badge size="xs" tone="warning">Offline</Badge> : null}
      </span>
    </span>
  );
}
