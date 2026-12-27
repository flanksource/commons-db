export type Session = {
  token: string;
  initial: { file: string; text: string };
  capabilities: { version: string; protocols: string[] };
};
export type Result = {
  index: number;
  name: string;
  body: string;
  headers?: Record<string, string[]>;
  http_code: number;
  time_total: number;
  time_namelookup: number;
  time_connect: number;
  time_appconnect: number;
  time_starttransfer: number;
  size_download: number;
  diagnostics?: string;
  error?: string;
};
export async function api(path: string, token = "", body?: unknown, signal?: AbortSignal) {
  const res = await fetch("/api/" + path, {
    method: body ? "POST" : "GET",
    body: body ? JSON.stringify(body) : undefined,
    headers: { "X-Fcurl-Token": token, "Content-Type": "application/json" },
    signal,
  });
  if (!res.ok) throw Error((await res.text()).trim());
  return res;
}
export async function events(response: Response, accept: (event: string, data: Result) => void) {
  if (!response.body) throw Error("No event stream");
  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
  let buffer = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) throw Error("Run ended before completion");
    buffer += value;
    let end;
    while ((end = buffer.indexOf("\n\n")) >= 0) {
      const [event, line] = buffer.slice(0, end).split("\n");
      buffer = buffer.slice(end + 2);
      const kind = event.slice(7),
        data = JSON.parse(line.slice(6));
      if (kind === "error") throw Error(data);
      accept(kind, data);
      if (kind === "done") return;
    }
  }
}
