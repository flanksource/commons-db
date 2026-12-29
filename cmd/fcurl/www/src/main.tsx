import { createRoot } from "react-dom/client";
import { useEffect, useMemo, useRef, useState } from "react";
import { MonacoProvider } from "@flanksource/clicky-ui/monaco";
import type { JsonSchemaObject } from "@flanksource/clicky-ui/components";
import {
  UiAdd,
  UiCheck,
  UiCode2,
  UiEye,
  UiFileCode,
  UiFolder,
  UiGlobe,
  UiGrid,
  UiKey,
  UiPlayCircle,
  UiSave,
  UiTerminal,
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
  title,
  variables,
  prepareRun,
  type Environment,
  type Part,
} from "./model";
import { RequestControls, RequestList } from "./Requests";
import { Editor, Form } from "./Editor";
import { ResponsePanel } from "./Response";
import { Environments } from "./Environments";

const worker = (label: string) => (label === "yaml" ? new WorkerYaml() : new WorkerEditor());
const demo =
  "name: List projects\nmethod: GET\nurl: '{{baseUrl}}/sample/projects'\nheaders:\n  Accept: application/json\ntimeout: 10s\n---\nname: Delayed response\nmethod: GET\nurl: '{{baseUrl}}/sample/slow'\ntimeout: 10s\n";
const empty = "name: New request\nurl: https://example.com/\n";
const fallback: JsonSchemaObject = { type: "object", properties: {} };

function useSchema(protocol: string, token: string, fail: (message: string) => void) {
  const [schemas, setSchemas] = useState<Record<string, JsonSchemaObject>>({});
  const schema = schemas[protocol];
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
  }, [protocol, token, schema, fail]);
  return schema;
}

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
  const abort = useRef<AbortController | null>(null);
  const current = parts[index],
    rows = envs[env].vars;
  const parsed = useMemo(() => parts.map((p) => parse(p.text)), [parts]);
  const { value, error: invalid } = parsed[index];
  const problem = invalid || error;
  const protocol = scheme(value, rows),
    schema = useSchema(protocol, token, fail);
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

  const status = message || (busy ? "Running…" : "");
  return (
    <main className="workbench">
      <Toolbar busy={busy} env={env} envs={envs} open={open}
        addExamples={() => { replace([...parts, ...split(examples)], parts.length); tab("YAML"); }}
        download={() => save(file, source(parts))} choose={(i) => { choose(i); reset(); }}
        configure={() => configure(true)} runAll={() => void run(true)} />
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
        <RequestList parts={parts} parsed={parsed} rows={rows} results={results} active={active} index={index}
          select={(i) => { select(i); clear(); }} />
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
        <RequestControls request={parsed[index]} index={index} last={index === parts.length - 1}
          busy={busy} protocol={protocol} protocols={capabilities.protocols} formChange={formChange}
          move={move} duplicate={() => create(true)} remove={remove}
          cancel={() => abort.current?.abort()} run={() => void run(false)} />
        {problem && (
          <div role="alert" className="error">
            {problem}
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
          <span>{status}</span>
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

function Toolbar({ busy, env, envs, open, addExamples, download, choose, configure, runAll }: {
  busy: boolean;
  env: number;
  envs: Environment[];
  open: (file: File) => Promise<void>;
  addExamples: () => void;
  download: () => void;
  choose: (index: number) => void;
  configure: () => void;
  runAll: () => void;
}) {
  const picker = useRef<HTMLInputElement>(null);
  return (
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
      <button disabled={busy} title="Append HTTPS, FTP, IMAPS and DICT requests" onClick={addExamples}>
        <UiFileCode /> Add examples
      </button>
      <button onClick={download}>
        <UiSave />
        Save
      </button>
      <div className="row push environment">
        <UiGlobe />
        <select
          aria-label="Active environment"
          disabled={busy}
          value={env}
          onChange={(e) => choose(+e.target.value)}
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
          onClick={configure}
        >
          <UiKey />
        </button>
      </div>
      <button className="outlined" disabled={busy} onClick={runAll}>
        <UiPlayCircle />
        Run all
      </button>
    </header>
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
