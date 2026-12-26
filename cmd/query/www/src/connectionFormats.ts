import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { mountPath } from "./mount";
import { WORKSPACES_QUERY_KEY } from "./workspacesQuery";

/** An index family the server recognised (cmd/query/connections/browser_formats.go). */
export type DetectedFormat = {
  format: string;
  title: string;
  signal: "traces" | "logs";
  index: string;
  newest: { index: string; created: string };
  /** The connection already names this family as its index. */
  current?: boolean;
  /** Why a recognised span index cannot be read as traces. */
  problem?: string;
  /** Connection properties that point the trace view at these spans. */
  properties?: { index: string; format: string };
  /** A log profile over these indexes, short of the connection it runs against. */
  profile?: { provider: Record<string, unknown> } & Record<string, unknown>;
};

export type DetectedFormats = {
  formats: DetectedFormat[];
  truncated?: boolean;
  truncateReason?: string;
};

export type FormatsConnection = {
  name: string;
  namespace?: string;
  read_only?: boolean;
  virtual?: boolean;
  properties?: Record<string, string>;
};

export class RequestError extends Error {
  constructor(message: string, readonly code?: string, readonly context?: Record<string, unknown>) {
    super(message);
    this.name = "RequestError";
  }
}

/** The server answers a failure with `{code,message,context}`, `{error}` or plain text. */
export async function responseError(response: Response): Promise<RequestError> {
  const text = (await response.text()).trim();
  const fallback = new RequestError(text || `request failed: ${response.status}`);
  if (!text.startsWith("{")) return fallback;
  let body: { code?: unknown; message?: unknown; error?: unknown; context?: Record<string, unknown> };
  try {
    body = JSON.parse(text) as typeof body;
  } catch {
    return fallback;
  }
  const message = [body.message, body.error].find((item): item is string => typeof item === "string" && item !== "");
  return message ? new RequestError(message, typeof body.code === "string" ? body.code : undefined, body.context) : fallback;
}

async function request<T>(url: string, init: RequestInit): Promise<T> {
  const response = await fetch(url, init);
  if (!response.ok) throw await responseError(response);
  return (await response.json()) as T;
}

const connectionUrl = (id: string) => `${mountPath}/api/v1/connection/${encodeURIComponent(id)}`;

export function useDetectedFormats(id: string) {
  return useQuery({
    queryKey: ["connection-formats", id],
    queryFn: ({ signal }) => request<DetectedFormats>(`${connectionUrl(id)}/browser/formats`, { signal }),
    // Detection reads a mapping per index family, so it is not repeated on every visit.
    staleTime: 5 * 60_000,
    refetchOnWindowFocus: false,
    retry: false,
  });
}

export function useFormatsConnection(id: string) {
  return useQuery({
    queryKey: ["connection-record", id],
    queryFn: ({ signal }) =>
      request<FormatsConnection>(connectionUrl(id), { signal, headers: { Accept: "application/json" } }),
    retry: false,
  });
}

/** Writes the format's index and shape to the connection; the server merges `properties`. */
export function useSaveFormat(id: string, onSaved?: (format: DetectedFormat) => void) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (format: DetectedFormat) => {
      if (!format.properties) throw new Error(`${format.index} has no connection properties to save`);
      await request<unknown>(connectionUrl(id), {
        method: "PUT",
        headers: { "Content-Type": "application/json", Accept: "application/json" },
        body: JSON.stringify({ properties: format.properties }),
      });
    },
    onSuccess: async (_, format) => {
      await Promise.all([
        client.invalidateQueries({ queryKey: ["connection-record", id] }),
        client.invalidateQueries({ queryKey: ["connection-formats", id] }),
        client.invalidateQueries({ queryKey: WORKSPACES_QUERY_KEY }),
      ]);
      onSaved?.(format);
    },
  });
}
