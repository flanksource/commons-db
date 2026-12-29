import { parseDocument } from "yaml";
export type Values = Record<string, unknown>;
export type Part = { id: string; marker: string; text: string };
export type Variable = { key: string; value: string };
export type Environment = { name: string; vars: Variable[] };

export function split(text: string): Part[] {
  const parts: Part[] = [];
  let start = 0,
    marker = "";
  function add(end: number) {
    parts.push({ id: crypto.randomUUID(), marker, text: text.slice(start, end) });
  }
  for (const match of text.matchAll(/^---[ \t]*(?:#[^\r\n]*)?(?:\r?\n|$)/gm)) {
    if (
      start ||
      text
        .slice(0, match.index)
        .replace(/^\s*#.*$/gm, "")
        .trim()
    )
      add(match.index);
    marker = (parts.length ? "" : text.slice(0, match.index)) + match[0];
    start = match.index + match[0].length;
  }
  add(text.length);
  return parts;
}
export function source(parts: Part[]) {
  return parts
    .map(
      (p, i) => (i && !parts[i - 1].text.endsWith("\n") ? "\n" : "") + (p.marker || (i ? "---\n" : "")) + p.text,
    )
    .join("");
}
function mapping(v: unknown): v is Values {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}
export function parse(text: string): { value: Values; error?: string } {
  try {
    const doc = parseDocument(text);
    if (doc.errors.length) throw doc.errors[0];
    const value: unknown = doc.toJS({ maxAliasCount: 0 });
    if (!mapping(value)) throw Error("Expected a request mapping");
    return { value };
  } catch (e) {
    return { value: {}, error: String(e) };
  }
}
export function update(text: string, next: unknown): string {
  const doc = parseDocument(text);
  if (doc.errors.length) throw doc.errors[0];
  if (!mapping(next)) throw Error("Invalid form data");
  function apply(path: string[], prev: Values, value: Values) {
    for (const key of Object.keys(prev)) if (!Object.hasOwn(value, key)) doc.deleteIn([...path, key]);
    for (const [key, v] of Object.entries(value)) {
      const p = [...path, key],
        old = prev[key];
      if (mapping(v) && mapping(old)) apply(p, old, v);
      else if (JSON.stringify(old) !== JSON.stringify(v)) doc.setIn(p, v);
    }
  }
  apply([], doc.toJS({ maxAliasCount: 0 }), next);
  return doc.toString({ lineWidth: 0 });
}

export function variables(rows: Variable[]) {
  const vars: Record<string, string> = Object.create(null);
  for (const { key, value } of rows) {
    if (!/^[a-zA-Z_][\w.-]*$/.test(key)) throw Error("Enter a variable name");
    if (Object.hasOwn(vars, key)) throw Error("Duplicate variable " + key);
    vars[key] = value;
  }
  return vars;
}
export function prepareRun<T>(old: Record<string, T>, ids: string[]) {
  const pending = new Set(ids);
  return Object.fromEntries(Object.entries(old).filter(([id]) => !pending.has(id)));
}
export function save(name: string, data: BlobPart) {
  const href = URL.createObjectURL(new Blob([data]));
  const a = document.createElement("a");
  a.href = href;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(href), 1000);
}
export function title(v: Values, i: number) {
  return String(v.name || "Request " + (i + 1));
}
export function scheme(v: Values, vars: Variable[]) {
  const target = String(v.url ?? "").replace(
    /\{\{\s*([\w.-]+)\s*\}\}/g,
    (_, key) => vars.find((row) => row.key === key)?.value ?? "",
  );
  return /^([a-z0-9]+):/i.exec(target)?.[1]?.toLowerCase() || "https";
}
export function changeProtocol(v: Values, protocol: string): Values {
  const match = /^([a-z0-9]+):\/\/(.*)$/i.exec(String(v.url ?? ""));
  const url = protocol === "file" ? "file:///" : protocol + "://" + (match?.[2] || "example.com/");
  const family = (p: string) => p.replace(/^(http|ftp|imap|pop3|smtp|ldap|gopher|smb|ws)s$/, "$1");
  if (match && family(match[1].toLowerCase()) === family(protocol)) return { ...v, url };
  const next: Values = { url };
  for (const key of ["name", "disabled", "timeout"]) if (key in v) next[key] = v[key];
  return next;
}
export function method(v: Values, vars: Variable[]) {
  const protocol = scheme(v, vars);
  return ["http", "https"].includes(protocol)
    ? String(v.method || (v.body ? "POST" : "GET"))
    : protocol.toUpperCase();
}
