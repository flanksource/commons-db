import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Badge, DataTable } from "@flanksource/clicky-ui/data";
import { UiFolder } from "@flanksource/clicky-ui/icons";
import { barOf, searchOf, type Filters } from "./RowsTable";
import { addressOf, type Route } from "./navigation";
import { clock, foldersAt, type CheckFolder } from "./model";

type Folder = ReturnType<typeof foldersAt>[number];

/** The folders of checks where the page is: of repositories, or of one's branches. */
export function CheckFolders({ at, filters, tone = "", updated, emptyMessage }: { at: Route; filters: Filters; tone?: string; updated: number; emptyMessage: string }) {
  const search = filters.text;
  const { data, error, isPending } = useQuery({
    queryKey: ["check-folders", tone, search, updated],
    placeholderData: keepPreviousData,
    queryFn: async ({ signal }): Promise<CheckFolder[]> => {
      const response = await fetch("/api/check-folders?" + new URLSearchParams({ tone, search }), { signal });
      if (!response.ok) throw new Error(await response.text());
      return response.json();
    },
  });
  const number = "font-mono text-xs text-muted-foreground";
  return (
    <DataTable<Folder> data={foldersAt(data ?? [], at.repository)} getRowId={({ key }) => key} loading={isPending} error={error?.message} emptyMessage={emptyMessage} autoFilter={false} layout="auto"
      externalSearch={searchOf(filters)} filterBarProps={barOf(filters)} manualFilter defaultSort={{ key: "at", dir: "desc" }}
      getRowHref={({ key }) => addressOf(at.repository ? { ...at, branch: key } : { ...at, repository: key })}
      columns={[
        { key: "key", label: at.repository ? "Branch" : "Repository", sortable: true, grow: true, minWidth: 180, listRole: "title", render: (_, { key }) => (
          <span className="flex items-center gap-3 font-medium text-foreground"><UiFolder className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" /><span className="truncate">{key || "No branch"}</span></span>) },
        { key: "state", label: "State", sortable: false, shrink: true, minWidth: 180, listRole: "status", render: (_, folder) => <Tones {...folder} /> },
        { key: "checks", label: "Checks", sortable: true, shrink: true, align: "right", minWidth: 90, render: (_, { checks }) => <span className={number}>{checks}</span> },
        { key: "at", label: "Changed", sortable: true, shrink: true, minWidth: 116, render: (_, { at }) => <span className={number}>{clock(at, Date.now())}</span> },
      ]} />
  );
}

function Tones({ tones }: Folder) {
  return (
    <span className="flex items-center gap-1.5">
      {tones.bad ? <Badge tone="danger">{tones.bad} failed</Badge> : null}
      {tones.running ? <Badge tone="info">{tones.running} running</Badge> : null}
      {!tones.bad && !tones.running && tones.ok ? <Badge tone="success">{tones.ok} passed</Badge> : null}
    </span>
  );
}
