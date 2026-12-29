import { useState } from "react";
import { JsonSchemaForm, type JsonSchemaObject } from "@flanksource/clicky-ui/components";
import { MonacoSchemaEditor } from "@flanksource/clicky-ui/monaco";
import { changeProtocol, type Values } from "./model";

export function ProtocolPicker(props: {
  value: Values;
  protocol: string;
  choices: string[];
  disabled: boolean;
  change: (next: Values) => void;
}) {
  const { value, protocol, choices, disabled, change } = props;
  function pick(next: string) {
    const request = changeProtocol(value, next);
    const removed = Object.keys(value).filter((key) => !(key in request));
    if (String(value.url ?? "").startsWith("{{")) removed.push("the templated URL");
    if (removed.length && !window.confirm(`Switch to ${next.toUpperCase()} and clear ${removed.join(", ")}?`))
      return;
    change(request);
  }
  return (
    <select aria-label="Protocol" value={protocol} disabled={disabled} onChange={(e) => pick(e.target.value)}>
      {!choices.includes(protocol) && <option disabled value={protocol}>{protocol.toUpperCase()}</option>}
      {choices.map((p) => <option key={p} value={p}>{p.toUpperCase()}</option>)}
    </select>
  );
}

const options = {
  minimap: { enabled: false },
  fontSize: 14,
  lineHeight: 23,
  padding: { top: 14 },
  scrollBeyondLastLine: false,
  automaticLayout: true,
  tabSize: 2,
  wordWrap: "on" as const,
};
const ignore = () => {};
export function Editor({
  schema,
  text,
  id,
  change,
  protocol,
}: {
  schema: JsonSchemaObject;
  text: string;
  id: string;
  protocol: string;
  change: (s: string) => void;
}) {
  return (
    <MonacoSchemaEditor
      schema={schema}
      language="yaml"
      schemaUri={"fcurl://schemas/" + protocol + ".json"}
      path={"file:///request-" + id + ".yaml"}
      value={text}
      onChange={change}
      onValidationChange={ignore}
      options={options}
      height="100%"
    />
  );
}

const groups: Record<string, string> = {
  auth: "Authentication",
  tls: "TLS",
  dns: "DNS",
  ssh: "SSH",
  http: "HTTP",
  ftp: "FTP",
  smtp: "SMTP",
};
export function Form({
  schema,
  value,
  change,
}: {
  schema: JsonSchemaObject;
  value: Values;
  change: (v: unknown) => void;
}) {
  const [group, setGroup] = useState("Request");
  const properties = schema.properties ?? {};
  const sections = new Set(Object.keys(properties).filter((k) => k !== "headers" && properties[k].type === "object"));
  const tabs = ["Request", "Headers", "Body", ...sections].filter(
    (k) => (k !== "Headers" && k !== "Body") || k.toLowerCase() in properties,
  );
  const active = tabs.includes(group) ? group : "Request";
  const keys =
    active === "Request"
      ? Object.keys(properties).filter((k) => !sections.has(k) && k !== "headers" && k !== "body")
      : [active.toLowerCase()];
  const sub: JsonSchemaObject = {
    ...schema,
    properties: Object.fromEntries(keys.map((k) => [k, properties[k]])),
    required: active === "Request" ? ["url"] : [],
  };
  const data = Object.fromEntries(keys.filter((k) => k in value).map((k) => [k, value[k]]));
  return (
    <div className="form-view">
      <nav className="categories">
        {tabs.map((t) => (
          <button key={t} aria-pressed={active === t} onClick={() => setGroup(t)}>
            {groups[t] ?? t[0].toUpperCase() + t.slice(1)}
          </button>
        ))}
      </nav>
      <div className="form-fields">
        <JsonSchemaForm
          key={active}
          layout={{ mode: "stacked", valueMaxWidth: "100%" }}
          schema={sub}
          value={data}
          onChange={(next) => {
            const merged = { ...value };
            for (const k of keys) delete merged[k];
            change({ ...merged, ...next });
          }}
          showPreferencesMenu={false}
        />
      </div>
    </div>
  );
}
