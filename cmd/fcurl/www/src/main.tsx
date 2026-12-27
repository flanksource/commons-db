import { createRoot } from "react-dom/client";
import { useEffect, useMemo, useRef, useState } from "react";
import { MonacoProvider } from "@flanksource/clicky-ui/monaco";
import type { JsonSchemaObject } from "@flanksource/clicky-ui/components";
import {
  UiAdd,
  UiArrowDown,
  UiArrowUp,
  UiCheck,
  UiCode2,
  UiCopy,
  UiEye,
  UiFileCode,
  UiFolder,
  UiGlobe,
  UiGrid,
  UiKey,
  UiPlay,
  UiPlayCircle,
  UiSave,
  UiStop,
  UiTerminal,
  UiTrash,
} from "@flanksource/clicky-ui/icons";
import WorkerEditor from "monaco-editor/esm/vs/editor/editor.worker?worker";
import WorkerYaml from "./yaml.worker?worker";
import "@flanksource/clicky-ui/styles.css";
import "./style.css";
import "./responsive.css";
import { api, events, type Result, type Session } from "./api";
import examples from "../../examples/multi-protocol.yaml?raw";
import {
  parse,
  split,
  source,
  update,
  save,
  scheme,
  method,
  title,
  variables,
  prepareRun,
  type Environment,
  type Part,
} from "./model";
import { Editor, Form, ProtocolPicker } from "./Editor";
import { ResponsePanel } from "./Response";
import { Environments } from "./Environments";

const worker = (label: string) => (label === "yaml" ? new WorkerYaml() : new WorkerEditor());
const demo =
  "name: List projects\nmethod: GET\nurl: '{{baseUrl}}/sample/projects'\nheaders:\n  Accept: application/json\ntimeout: 10s\n---\nname: Delayed response\nmethod: GET\nurl: '{{baseUrl}}/sample/slow'\ntimeout: 10s\n";
const empty = "name: New request\nurl: https://example.com/\n";
const fallback: JsonSchemaObject = { type: "object", properties: {} };

function Workspace({ session }: { session: Session }) {
  const { token, initial, capabilities } = session;
  const [parts, setParts] = useState(() => split(initial.file ? initial.text : demo));
  const [file, setFile] = useState(initial.file || "examples.yaml");
  const [index, select] = useState(0),
    [view, tab] = useState("YAML");
  const [envs, environments] = useState<Environment[]>([
    { name: "Local", vars: initial.file ? [] : [{ key: "baseUrl", value: location.origin }] },
  ]);
  const [env, choose] = useState(0),
    [settings, configure] = useState(false);
  const [results, setResults] = useState<Record<string, Result>>({});
  const [active, start] = useState(""),
    [busy, setBusy] = useState(false),
    [keepGoing, keep] = useState(false);
  const [error, fail] = useState(""),
    [message, notify] = useState(""),
    [preview, show] = useState("");
  const [schemas, setSchemas] = useState<Record<string, JsonSchemaObject>>({});
  const abort = useRef<AbortController | null>(null),
    picker = useRef<HTMLInputElement>(null);
  const current = parts[index],
    rows = envs[env].vars;
  const parsed = useMemo(() => parts.map((p) => parse(p.text)), [parts]);
  const { value, error: invalid } = parsed[index];
  const protocol = scheme(value, rows),
    schema = schemas[protocol];
  const payload = useMemo(
    () => ({ sources: [{ file, text: source(parts) }], variables: variables(rows), index: index + 1 }),
    [parts, file, rows, index],
  );
  const done = Object.values(results);
  const failed = done.filter((r) => r.error).length;
  const clear = () => {
    notify("");
    fail("");
  };
  function reset() {
    clear();
    setResults({});
  }
  function replace(next: Part[], i: number) {
    setParts(next);
    select(i);
    clear();
  }
  function edit(text: string) {
    const edited = split(text);
    edited[0] = { ...edited[0], id: current.id, marker: edited[0].marker || current.marker };
    replace([...parts.slice(0, index), ...edited, ...parts.slice(index + 1)], index);
    setResults(prepareRun(results, [current.id]));
  }
  function formChange(v: unknown) {
    try {
      edit(update(current.text, v));
    } catch (e) {
      fail(String(e));
    }
  }
  function move(delta: number) {
    const next = [...parts];
    next.splice(index, 1);
    next.splice(index + delta, 0, current);
    replace(next, index + delta);
  }
  function create(copy: boolean) {
    const item = copy
      ? {
          ...current,
          id: crypto.randomUUID(),
          text: update(current.text, { ...value, name: title(value, index) + " copy" }),
        }
      : split(empty)[0];
    const next = [...parts];
    next.splice(index + 1, 0, item);
    replace(next, index + 1);
    tab("YAML");
  }
  function remove() {
    setResults(prepareRun(results, [current.id]));
    if (parts.length === 1) {
      replace(split(empty), 0);
      return;
    }
    replace(
      parts.filter((_, i) => i !== index),
      Math.min(parts.length - 2, index),
    );
  }
  useEffect(() => {
    if (schema) return;
    const ctl = new AbortController();
    api("schema/" + protocol, token, undefined, ctl.signal)
      .then((res) => res.json())
      .then((s) => setSchemas((old) => ({ ...old, [protocol]: s })))
      .catch((e) => {
        if (!ctl.signal.aborted) fail(String(e));
      });
    return () => ctl.abort();
  }, [protocol, token, schema]);
  useEffect(() => {
    if (view !== "Preview") return;
    const ctl = new AbortController();
    show("Resolving…");
    api("preview", token, payload, ctl.signal)
      .then((r) => r.json())
      .then(([v]) => show(JSON.stringify(v, null, 2)))
      .catch((e) => {
        if (!ctl.signal.aborted) show(String(e));
      });
    return () => ctl.abort();
  }, [view, payload, token]);
  async function run(all: boolean) {
    if (busy) return;
    const controller = new AbortController();
    abort.current = controller;
    setBusy(true);
    clear();
    const ids = all ? parts.map((p) => p.id) : [current.id];
    setResults((old) => prepareRun(old, ids));
    try {
      const res = await api(
        "run",
        token,
        { ...payload, index: all ? 0 : index + 1, continueOnError: keepGoing },
        controller.signal,
      );
      await events(res, (kind, data) => {
        if (kind === "done") {
          notify("Run complete");
          return;
        }
        const id = parts[data.index - 1].id;
        if (kind === "start") start(id);
        if (kind === "result") setResults((old) => ({ ...old, [id]: data }));
      });
    } catch (e) {
      if (controller.signal.aborted) notify("Cancelled");
      else fail(String(e));
    } finally {
      setBusy(false);
      start("");
      abort.current = null;
    }
  }
  async function validate() {
    clear();
    try {
      const docs = await (await api("validate", token, { ...payload, index: 0 })).json();
      notify(docs.length + " valid request" + (docs.length === 1 ? "" : "s"));
    } catch (e) {
      fail(String(e));
    }
  }
  async function open(chosen: File) {
    try {
      const text = await chosen.text();
      reset();
      replace(split(text), 0);
      setFile(chosen.name);
      tab("YAML");
    } catch (e) {
      fail(String(e));
    }
  }

  return (
    <main className="workbench">
      <header className="topbar">
        <div className="brand">
          <span>
            <UiTerminal size={22} />
          </span>
          fcurl
        </div>
        <input
          type="file"
          hidden
          ref={picker}
          accept=".yaml,.yml,.json"
          onChange={(e) => {
            const f = e.target.files?.[0];
            if (f) void open(f);
            e.target.value = "";
          }}
        />
        <button disabled={busy} onClick={() => picker.current?.click()}>
          <UiFolder />
          Open
        </button>
        <button disabled={busy} title="Append HTTPS, FTP, IMAPS and DICT requests" onClick={() => {
          replace([...parts, ...split(examples)], parts.length);
          tab("YAML");
        }}>
          <UiFileCode /> Add examples
        </button>
        <button onClick={() => save(file, source(parts))}>
          <UiSave />
          Save
        </button>
        <div className="row push environment">
          <UiGlobe />
          <select
            aria-label="Active environment"
            disabled={busy}
            value={env}
            onChange={(e) => {
              choose(+e.target.value);
              reset();
            }}
          >
            {envs.map((v, k) => (
              <option key={k} value={k}>
                {v.name}
              </option>
            ))}
          </select>
          <button
            disabled={busy}
            aria-label="Environments"
            title="Manage variables"
            onClick={() => configure(true)}
          >
            <UiKey />
          </button>
        </div>
        <button className="outlined" disabled={busy} onClick={() => void run(true)}>
          <UiPlayCircle />
          Run all
        </button>
      </header>
      <aside>
        <div className="file">
          <UiFileCode />
          <strong>{file}</strong>
        </div>
        <div className="row side-title">
          Requests <span>{parts.length}</span>
          <button
            disabled={busy}
            className="push"
            title="Add request"
            aria-label="Add request"
            onClick={() => create(false)}
          >
            <UiAdd />
          </button>
        </div>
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
                onClick={() => {
                  select(i);
                  clear();
                }}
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
        <div className="aside-foot">
          <label>
            <input type="checkbox" checked={keepGoing} disabled={busy} onChange={(e) => keep(e.target.checked)} />{" "}
            Continue on error
          </label>
          <button disabled={busy} onClick={() => void validate()}>
            <UiCheck />
            Validate all
          </button>
          <div>
            <i />
            curl {capabilities.version} · {capabilities.protocols.length} protocols
          </div>
        </div>
      </aside>
      <article>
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
              disabled={busy || index === parts.length - 1}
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
              onClick={() => create(true)}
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
            <ProtocolPicker value={value} protocol={protocol} choices={capabilities.protocols}
              disabled={busy || !!invalid} change={formChange} />
            <input
              aria-label="Request URL"
              disabled={busy || !!invalid}
              value={String(value.url ?? "")}
              onChange={(e) => formChange({ ...value, url: e.target.value })}
            />
          </div>
          {busy ? (
            <button className="stop" onClick={() => abort.current?.abort()}>
              <UiStop />
              Cancel
            </button>
          ) : (
            <button className="primary" disabled={!!invalid || !!value.disabled} onClick={() => void run(false)}>
              <UiPlay />
              Run
            </button>
          )}
        </div>
        {(invalid || error) && (
          <div role="alert" className="error">
            {invalid || error}
          </div>
        )}
        <nav className="tabs">
          {[
            ["YAML", UiCode2],
            ["Form", UiGrid],
            ["Preview", UiEye],
          ].map(([t, Icon]) => (
            <button
              key={String(t)}
              aria-pressed={view === t}
              disabled={!!invalid && t !== "YAML"}
              onClick={() => tab(String(t))}
            >
              <Icon />
              {String(t)}
            </button>
          ))}
          <span className="push metric">{protocol.toUpperCase()}</span>
        </nav>
        <section
          className="editor"
          ref={(el) => {
            if (el) el.inert = busy;
          }}
        >
          {view === "Preview" ? (
            <pre>{preview}</pre>
          ) : view === "Form" && !invalid ? (
            schema ? (
              <Form key={current.id} value={value} schema={schema} change={formChange} />
            ) : (
              <p>Schema unavailable</p>
            )
          ) : (
            <Editor
              key={current.id}
              id={current.id}
              text={current.text}
              change={edit}
              schema={schema ?? fallback}
              protocol={protocol}
            />
          )}
        </section>
        <ResponsePanel key={current.id} result={results[current.id]} running={current.id === active} />
        <footer>
          <span>{message || (busy ? "Running…" : "")}</span>
          <span className="push">
            {done.length} completed · {failed} failed
          </span>
        </footer>
      </article>
      {settings && (
        <Environments
          initial={envs}
          index={env}
          close={() => configure(false)}
          save={(next, i) => {
            environments(next);
            choose(i);
            configure(false);
            reset();
          }}
        />
      )}
    </main>
  );
}
const root = createRoot(document.getElementById("root")!);
api("session")
  .then((res) => res.json())
  .then((session) =>
    root.render(
      <MonacoProvider getWorker={worker}>
        <Workspace session={session} />
      </MonacoProvider>,
    ),
  )
  .catch((e) => root.render(<p role="alert">{String(e)}</p>));
