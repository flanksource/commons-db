import type { ReactNode } from "react";
import { formatDuration } from "@flanksource/clicky-ui/utils";
import { Badge, DataTable, ProgressBar, type BadgeTone, type DataTableColumn, type DataTableProps } from "@flanksource/clicky-ui/data";
import { SegmentedControl } from "@flanksource/clicky-ui/components";
import { UiCircleOutline, UiFolderGit, UiGitCommit, UiGitPr, UiListChecks } from "@flanksource/clicky-ui/icons";
import { clock, link, ranFor, type Check, type Kind, type Row, type Tone } from "./model";
import { useNow } from "./useView";

const icons = { push: UiGitCommit, pull_request: UiGitPr, check: UiListChecks, repository: UiFolderGit, other: UiCircleOutline } satisfies Record<Kind, unknown>;
const badges: Record<Tone, BadgeTone> = { ok: "success", bad: "danger", warn: "warning", running: "info", done: "neutral", none: "neutral" };
const bars: Record<Tone, string> = { bad: "bg-red-500", warn: "bg-yellow-400", ok: "bg-green-500", none: "bg-muted-foreground", done: "bg-muted-foreground", running: "bg-blue-200 dark:bg-blue-900" };

export function State({ row }: { row: Pick<Row, "state" | "tone"> }) {
  return row.state ? <Badge tone={badges[row.tone]}>{row.state}</Badge> : null;
}

/** How long a check took, or has been running. */
export function Duration({ of }: { of: Pick<Check, "tone" | "startedAt" | "completedAt"> }) {
  return of.completedAt ? <Took ms={ranFor(of, 0)} /> : <Running of={of} />;
}

function Running({ of }: Parameters<typeof Duration>[0]) {
  return <Took ms={ranFor(of, useNow())} />;
}

function Took({ ms }: { ms?: number }) {
  return ms === undefined ? null : <span className="font-mono text-xs whitespace-nowrap text-muted-foreground">{formatDuration(ms < 1000 ? ms : Math.round(ms / 1000) * 1000)}</span>;
}

function CheckBar({ checks }: { checks: Check[] }) {
  const segments = (Object.keys(bars) as Tone[]).map((tone) => {
    const of = checks.filter((check) => check.tone === tone);
    return { count: of.length, color: bars[tone], label: of[0]?.state ?? "" };
  }).filter(({ count }) => count > 0);
  return <ProgressBar label="Checks" height="h-1" className="mt-1.5" total={checks.length} segments={segments} />;
}

function What({ row, linked }: { row: Row; linked: boolean }) {
  const Glyph = icons[row.kind], url = linked ? link(row.url) : undefined;
  return (
    <div className="flex min-w-0 items-center gap-3">
      <Glyph className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
      <div className="min-w-0">
        <div className="truncate font-medium text-foreground">{url ? <a className="hover:underline" href={url} target="_blank" rel="noreferrer">{row.title}</a> : row.title}</div>
        <div className="truncate text-xs text-muted-foreground">{[row.repository, row.sender, row.verb].filter(Boolean).join(" · ")}</div>
      </div>
    </div>
  );
}

/** A search and the choices beside it. */
export interface Filters { hint: string; text: string; search: (text: string) => void; choices: [string, string][]; chosen: string; choose: (id: string) => void; action?: ReactNode }

const width = (pixels: number) => ({ minWidth: pixels, maxWidth: pixels });

/** Rows of the live view, or of an L0 table. The keys are those to sort by, and open is the address of a row's page. */
export function RowsTable({ rows, time, what, state, duration, commit, sortable = false, open, filters, ...table }: {
  rows: Row[]; time: string; what: { key: string; label: string }; state?: string; duration?: string; commit?: boolean; sortable?: boolean; open?: (row: Row) => string; filters?: Filters;
} & Partial<DataTableProps<Row>>) {
  const columns: DataTableColumn<Row>[] = [
    { key: "at", label: time, sortable, listRole: "meta", shrink: true, ...width(116), render: (_, row) => <span className="font-mono text-xs text-muted-foreground">{clock(row.at, Date.now())}</span> },
    { ...what, sortable, listRole: "title", grow: true, minWidth: 160, render: (_, row) => <What row={row} linked={!open} /> },
  ];
  if (state) columns.push({ key: state, label: "State", sortable, listRole: "status", shrink: true, ...width(132), render: (_, row) => <><State row={row} />{row.checks && <CheckBar checks={row.checks} />}</> });
  if (duration) columns.push({ key: duration, label: "Duration", sortable, listRole: "meta", shrink: true, align: "right", ...width(96), render: (_, row) => <Duration of={row} /> });
  if (commit) columns.push({ key: "sha", label: "Commit", sortable, listRole: "hidden", shrink: true, ...width(92), render: (_, row) => <span className="font-mono text-xs text-muted-foreground">{row.sha?.slice(0, 7)}</span> });
  return (
    <DataTable<Row> data={rows} columns={filters ? columns : columns.map((column) => ({ ...column, hideable: false }))} getRowId={(row) => row.id ?? row.key} getRowHref={open} autoFilter={false} layout="auto"
      {...(filters ? { externalSearch: searchOf(filters), filterBarProps: barOf(filters) } : { showGlobalFilter: false, showDensityControl: false })} {...table} />
  );
}

export const searchOf = ({ hint, text, search }: Filters) => ({ value: text, onChange: search, placeholder: hint, ariaLabel: hint });
export const barOf = ({ choices, chosen, choose, action }: Filters) => ({
  className: "max-sm:flex-wrap",
  children: (
    <>
      {choices.length > 0 && <SegmentedControl aria-label="Show" size="sm" wrap className="max-sm:order-last max-sm:basis-full" value={chosen} onChange={choose} options={choices.map(([id, label]) => ({ id, label }))} />}
      {action}
    </>
  ),
});
