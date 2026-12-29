import { UiArrowDown, UiArrowUp, UiCopy, UiPlay, UiStop, UiTrash } from "@flanksource/clicky-ui/icons";
import { ProtocolPicker } from "./Editor";
import { method, title, type Part, type Variable, type parse } from "./model";
import type { Result } from "./api";

export function RequestList({ parts, parsed, rows, results, active, index, select }: {
  parts: Part[];
  parsed: ReturnType<typeof parse>[];
  rows: Variable[];
  results: Record<string, Result>;
  active: string;
  index: number;
  select: (index: number) => void;
}) {
  return (
    <div className="requests">
      {parts.map((p, i) => {
        const v = parsed[i].value,
          m = method(v, rows),
          r = results[p.id];
        return (
          <button
            key={p.id}
            aria-pressed={i === index}
            className={v.disabled ? "muted" : ""}
            onClick={() => select(i)}
          >
            <span className="row">
              <small className={m === "GET" ? "get" : "verb"}>{m}</small>
              <b>{title(v, i)}</b>
            </span>
            <span className="path">{String(v.url ?? "Missing URL")}</span>
            {(r || active === p.id || !!v.disabled || parsed[i].error) && (
              <span className={"state " + (parsed[i].error || r?.error || r?.http_code >= 400 ? "bad" : "")}>
                {parsed[i].error
                  ? "Invalid YAML"
                  : v.disabled
                    ? "Disabled"
                    : active === p.id
                      ? "Running…"
                      : r.error
                        ? "Failed"
                        : (r.http_code || "OK") + " · " + Math.round(r.time_total * 1000) + " ms"}
              </span>
            )}
          </button>
        );
      })}
    </div>
  );
}

export function RequestControls({ request, index, last, busy, protocol, protocols, formChange, move, duplicate, remove, cancel, run }: {
  request: ReturnType<typeof parse>;
  index: number;
  last: boolean;
  busy: boolean;
  protocol: string;
  protocols: string[];
  formChange: (value: unknown) => void;
  move: (delta: number) => void;
  duplicate: () => void;
  remove: () => void;
  cancel: () => void;
  run: () => void;
}) {
  const { value, error: invalid } = request;
  return (
    <>
      <div className="row heading">
        <h1>{title(value, index)}</h1>
        <div className="row push tools">
          <label>
            <input
              type="checkbox"
              disabled={busy || !!invalid}
              checked={!value.disabled}
              onChange={(e) => formChange({ ...value, disabled: !e.target.checked })}
            />{" "}
            Enabled
          </label>
          <button disabled={busy || index === 0} title="Move up" aria-label="Move up" onClick={() => move(-1)}>
            <UiArrowUp />
          </button>
          <button
            disabled={busy || last}
            title="Move down"
            aria-label="Move down"
            onClick={() => move(1)}
          >
            <UiArrowDown />
          </button>
          <button
            disabled={busy || !!invalid}
            title="Duplicate"
            aria-label="Duplicate"
            onClick={duplicate}
          >
            <UiCopy />
          </button>
          <button disabled={busy} title="Delete" aria-label="Delete" onClick={remove}>
            <UiTrash />
          </button>
        </div>
      </div>
      <div className="row address">
        <div className="url">
          <ProtocolPicker value={value} protocol={protocol} choices={protocols}
            disabled={busy || !!invalid} change={formChange} />
          <input
            aria-label="Request URL"
            disabled={busy || !!invalid}
            value={String(value.url ?? "")}
            onChange={(e) => formChange({ ...value, url: e.target.value })}
          />
        </div>
        {busy ? (
          <button className="stop" onClick={cancel}>
            <UiStop />
            Cancel
          </button>
        ) : (
          <button className="primary" disabled={!!invalid || !!value.disabled} onClick={run}>
            <UiPlay />
            Run
          </button>
        )}
      </div>
    </>
  );
}
