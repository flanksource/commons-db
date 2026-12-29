import { Button, Checkbox, Select, StatusDot } from "@flanksource/clicky-ui";
import { DataTable, TimeseriesPanel, type DataTableColumn } from "@flanksource/clicky-ui/data";
import { formatDuration } from "@flanksource/clicky-ui/utils";
import { useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import type { RecordingTarget } from "./recordings";
import { plotMetrics, seenRequests, type ActivityRow, type PlottedPanel, type SeenRequest } from "./serverMetrics";
import { useRecording } from "./useRecording";

const RANGES = [
  { value: "15", label: "Last 15 minutes" },
  { value: "60", label: "Last hour" },
  { value: "360", label: "Last 6 hours" },
  { value: "1440", label: "Last 24 hours" },
  { value: "10080", label: "Last 7 days" },
];

type RecordingState = ReturnType<typeof useRecording>;

/** Whether a data source is being recorded, and the window shown. */
function RecordingBar({ state, minutes, onMinutesChange, children }: { state: RecordingState; minutes: number; onMinutesChange: (minutes: number) => void; children?: ReactNode }) {
  const { live, starting } = state;
  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center gap-3 text-sm">
        <div className="w-44">
          <Select aria-label="Time range" value={String(minutes)} options={RANGES} onChange={(event) => onMinutesChange(Number(event.target.value))} />
        </div>
        <RecordingStatus live={live} starting={starting} />
        {live ? (
          <>
            <Button size="sm" variant="outline" onClick={state.stop}>Stop</Button>
            {state.own ? <Checkbox checked={state.keep} onChange={state.setKeep} label="Keep recording when I leave" /> : null}
          </>
        ) : (
          <Button size="sm" disabled={starting} onClick={state.record}>Record</Button>
        )}
        {children}
      </div>
      {state.error ? <p role="alert" className="text-sm text-destructive">{state.error.message}</p> : null}
      {state.problem ? <p role="alert" className="text-sm text-destructive">The last reading failed: {state.problem}</p> : null}
      {state.unavailable.length > 0 ? (
        <p className="text-sm text-muted-foreground">Some measurements could not be read: {state.unavailable.join("; ")}</p>
      ) : null}
    </div>
  );
}

function RecordingStatus({ live, starting }: Pick<RecordingState, "live" | "starting">) {
  const until = live?.stopAt ? new Date(live.stopAt).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) : undefined;
  return (
    <>
      <StatusDot status={live ? "success" : starting ? "info" : "neutral"} title={live ? "Recording" : starting ? "Starting" : "Not recording"} />
      <span role="status">{live ? `Recording${until ? ` until ${until}` : ""}` : starting ? "Starting to record…" : "Not recording"}</span>
    </>
  );
}

type ToolProps = { connectionId: string; within?: string | undefined };

const windowStart = (minutes: number) => Date.now() - minutes * 60_000;

export function MetricsTool({ connectionId, within }: ToolProps) {
  const [minutes, setMinutes] = useState(60);
  const state = useRecording<ActivityRow>({ kind: "server_activity", connectionId }, minutes);
  const panels = plotMetrics(state.recorded, { database: within, from: windowStart(minutes) });
  return (
    <div className="space-y-3 pb-4">
      <RecordingBar state={state} minutes={minutes} onMinutesChange={setMinutes} />
      {panels.length > 0 ? (
        <div className="grid gap-3 md:grid-cols-2 2xl:grid-cols-3">
          {panels.map((panel) => <MetricChart key={`${panel.title}/${minutes}`} panel={panel} />)}
        </div>
      ) : state.error ? null : (
        <p className="py-8 text-center text-sm text-muted-foreground">
          {state.loading ? "Reading the server…" : within ? `Nothing has run in ${within} in this window.` : "Nothing was recorded in this window."}
        </p>
      )}
    </div>
  );
}

function MetricChart({ panel }: { panel: PlottedPanel }) {
  const id = useId();
  // The chart asks its loaders again on an interval; they answer with the latest rows.
  const latest = useRef(panel);
  useLayoutEffect(() => {
    latest.current = panel;
  });
  const names = panel.series.map(({ metric }) => metric).join(",");
  const series = useMemo(
    () =>
      panel.series.map(({ metric, label }) => ({
        id: `${id}/${metric}`, label,
        load: async () => ({ id: `${id}/${metric}`, points: latest.current.series.find((item) => item.metric === metric)?.points ?? [] }),
      })),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [id, names],
  );
  return <TimeseriesPanel title={panel.title} unit={panel.unit} variant="line" refreshMs={2_000} series={series} />;
}

const milliseconds = (value: unknown) => (typeof value === "number" ? formatDuration(value, { from: "ms" }) : "");

const HISTORY_COLUMNS: DataTableColumn<SeenRequest>[] = [
  { key: "startedAt", label: "Started", kind: "timestamp", sortable: true, shrink: true },
  { key: "running", label: "Status", shrink: true, filterable: true, accessor: (row) => (row.running ? "Running" : "Ended") },
  { key: "elapsedMs", label: "Elapsed", sortable: true, shrink: true, align: "right", accessor: (row) => row.elapsedMs ?? 0, render: milliseconds },
  { key: "database", label: "Database", filterable: true, shrink: true },
  { key: "statement", label: "Statement", grow: true, minWidth: 240, cellClassName: "font-mono text-xs" },
  { key: "cpuMs", label: "CPU", sortable: true, shrink: true, align: "right", render: milliseconds },
  { key: "state", label: "Last state", filterable: true, shrink: true },
  { key: "wait", label: "Waited on", filterable: true, shrink: true },
  { key: "blockedBy", label: "Blocked by", shrink: true },
  { key: "user", label: "User", filterable: true, shrink: true },
  { key: "application", label: "Application", filterable: true, shrink: true },
];

export function HistoryTool({ connectionId, within }: ToolProps) {
  const [minutes, setMinutes] = useState(60);
  const state = useRecording<ActivityRow>({ kind: "server_activity", connectionId }, minutes);
  const rows = seenRequests(state.recorded, { database: within, from: windowStart(minutes), live: state.live?.id });
  // A column this kind of server never fills is not worth its width.
  const columns = HISTORY_COLUMNS.filter(({ key }) => (key !== "database" || !within) && (rows.length === 0 || rows.some((row) => row[key as keyof SeenRequest] != null)));
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3">
      <RecordingBar state={state} minutes={minutes} onMinutesChange={setMinutes}>
        <span className="text-muted-foreground">Read every 10 seconds, so shorter requests can be missed.</span>
      </RecordingBar>
      <DataTable<SeenRequest>
        data={rows}
        columns={columns}
        loading={state.loading && rows.length === 0}
        emptyMessage="No requests were seen while recording in this window."
        getRowId={(row) => row.key}
        defaultSort={{ key: "startedAt", dir: "desc" }}
        autoFilter
        renderExpandedRow={(row) => <pre className="max-h-96 overflow-auto whitespace-pre-wrap p-3 text-xs">{row.statement || "No statement was reported."}</pre>}
      />
    </div>
  );
}

type EventRow = {
  key: string;
  lastSeen: string;
  firstSeen: string;
  type: string;
  reason: string;
  namespace?: string;
  kind: string;
  name: string;
  message: string;
  count: number;
  source?: string;
};

const EVENT_COLUMNS: DataTableColumn<EventRow>[] = [
  { key: "lastSeen", label: "Last seen", kind: "timestamp", sortable: true, shrink: true },
  {
    key: "type", label: "Type", filterable: true, shrink: true,
    render: (value) => <span className={value === "Warning" ? "text-amber-700 dark:text-amber-400" : ""}>{String(value)}</span>,
  },
  { key: "reason", label: "Reason", filterable: true, shrink: true },
  { key: "message", label: "Message", grow: true, minWidth: 240 },
  { key: "kind", label: "Kind", filterable: true, shrink: true },
  { key: "name", label: "Name", filterable: true, shrink: true, maxWidth: 220 },
  { key: "namespace", label: "Namespace", filterable: true, shrink: true },
  { key: "count", label: "Count", sortable: true, shrink: true, align: "right" },
  { key: "source", label: "Source", filterable: true, shrink: true },
];

export function EventsTool({ connectionId, within }: ToolProps) {
  const [minutes, setMinutes] = useState(60);
  const target: RecordingTarget = { kind: "kubernetes_events", connectionId, namespace: within };
  const state = useRecording<EventRow>(target, minutes);
  const from = windowStart(minutes);
  const events = new Map<string, EventRow>();
  for (const { rows } of state.recorded)
    for (const row of rows) {
      const known = events.get(row.key);
      if (Date.parse(row.lastSeen) < from || (within && row.namespace !== within) || (known && known.lastSeen >= row.lastSeen)) continue;
      events.set(row.key, row);
    }
  const rows = [...events.values()];
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3">
      <RecordingBar state={state} minutes={minutes} onMinutesChange={setMinutes} />
      <DataTable<EventRow>
        data={rows}
        columns={within ? EVENT_COLUMNS.filter(({ key }) => key !== "namespace") : EVENT_COLUMNS}
        loading={state.loading && rows.length === 0}
        emptyMessage="No events in this window."
        getRowId={(row) => row.key}
        defaultSort={{ key: "lastSeen", dir: "desc" }}
        autoFilter
        renderExpandedRow={(row) => <pre className="whitespace-pre-wrap p-3 text-xs">{row.message}</pre>}
      />
    </div>
  );
}
