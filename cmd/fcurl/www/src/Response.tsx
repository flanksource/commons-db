import { useState } from "react";
import { UiDownload, UiTerminal, UiClock } from "@flanksource/clicky-ui/icons";
import formatXML from "xml-formatter";
import type { Result } from "./api";
import { save } from "./model";

function pretty(text: string) {
  try {
    if (text.trimStart().startsWith("<")) return formatXML(text, { collapseContent: true, indentation: "  " });
    return JSON.stringify(JSON.parse(text), null, 2);
  } catch {
    return text;
  }
}
const ms = (s: number) => (s * 1000).toFixed(1) + " ms";
export function ResponsePanel({ result, running }: { result?: Result; running: boolean }) {
  const [search, setSearch] = useState("");
  const [tab, setTab] = useState("Body"),
    [raw, setRaw] = useState(false);
  const data = result ? Uint8Array.from(atob(result.body ?? ""), (c) => c.charCodeAt(0)) : new Uint8Array();
  const text = new TextDecoder().decode(data);
  const binary = text.includes("\0") || text.includes("�");
  return (
    <section className="response">
      <ResponseHeader result={result} data={data} />
      {!result ? (
        <div className="empty">
          <span>
            <UiTerminal size={22} />
          </span>
          <strong>{running ? "Sending request…" : "Ready to run"}</strong>
          <p>{running ? "Waiting for a response" : "Run a request to inspect its response here."}</p>
        </div>
      ) : (
        <>
          <nav className="tabs">
            {["Body", "Headers", "Timing", "Diagnostics"].map((t) => (
              <button key={t} aria-pressed={tab === t} onClick={() => setTab(t)}>
                {t}
                {t === "Headers" ? " (" + Object.keys(result.headers ?? {}).length + ")" : ""}
              </button>
            ))}
            {tab === "Body" && !binary && (
              <button className="push" onClick={() => setRaw(!raw)}>
                {raw ? "Pretty" : "Raw"}
              </button>
            )}
          </nav>
          <ResponseBody result={result} tab={tab} raw={raw} text={text} binary={binary} search={search} setSearch={setSearch} />
        </>
      )}
    </section>
  );
}

function ResponseHeader({ result, data }: { result?: Result; data: Uint8Array<ArrayBuffer> }) {
  return (
    <div className="section-header">
      <strong>Response</strong>
      {result && (
        <>
          <span className={result.error || result.http_code >= 400 ? "badge bad" : "badge"}>
            {result.error ? "Error" : result.http_code || "OK"}
          </span>
          <span className="metric">
            <UiClock />
            {ms(result.time_total)}
          </span>
          <span className="metric">{data.length.toLocaleString()} B</span>
          <button
            className="push"
            disabled={!data.length}
            onClick={() => save("response-" + result.index, data)}
          >
            <UiDownload />
            Download
          </button>
        </>
      )}
    </div>
  );
}

function ResponseBody({ result, tab, raw, text, binary, search, setSearch }: {
  search: string;
  setSearch: (value: string) => void;
  result: Result;
  tab: string;
  raw: boolean;
  text: string;
  binary: boolean;
}) {
  return (
    <div className="result">
      {result.error && <p className="error">{result.error}</p>}
      {tab === "Body" && (
        <pre>{binary ? "Binary response · download to view" : raw ? text : pretty(text)}</pre>
      )}
      {tab === "Headers" && (
        <>
          <label>
            Filter headers <input type="search" value={search} onChange={(e) => setSearch(e.target.value)} />
          </label>
          {Object.entries(result.headers ?? {})
            .filter(([key, v]) => (key + v.join(" ")).toLowerCase().includes(search.toLowerCase()))
            .map(([key, v]) => (
              <div className="hdr" key={key}>
                <b>{key}</b>
                <code>{v.join(", ")}</code>
              </div>
            ))}
        </>
      )}
      {tab === "Timing" &&
        Object.entries({
          "DNS lookup": result.time_namelookup,
          Connected: result.time_connect,
          "TLS ready": result.time_appconnect,
          "First byte": result.time_starttransfer,
          Total: result.time_total,
        }).map(([k, v]) => (
          <div className="timing" key={k}>
            {k}
            <progress value={v} max={result.time_total || 1} />
            {ms(v)}
          </div>
        ))}
      {tab === "Diagnostics" && (
        <pre>
          {result.diagnostics ||
            "No diagnostic lines. Enable verbose in the Diagnostics form to collect HTTP status lines."}
        </pre>
      )}
    </div>
  );
}
