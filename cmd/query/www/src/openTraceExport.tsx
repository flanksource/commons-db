import {
  Button,
  useClickyTableMenu,
  type ClickyDownloadOptions,
  type ExecutionResponse,
} from "@flanksource/clicky-ui";
import type { ReactNode } from "react";
import { traceSpansUrl } from "./profileOpenTrace";

/** Export of every span of the open trace, whatever filters or page the listing is on. */
export function useOpenTraceExport(
  listing: Pick<ExecutionResponse, "requestUrl" | "responseHeaders"> | null | undefined,
  traceId: string | undefined,
  total: number | undefined,
  download: ClickyDownloadOptions | undefined,
): { button: ReactNode; dialog: ReactNode } {
  const url = listing && traceId ? traceSpansUrl(listing, traceId) : undefined;
  const { actions, dialog } = useClickyTableMenu({
    url,
    download: url && download ? { ...download, scopes: ["all"] } : undefined,
    ...(total !== undefined ? { pagination: { page: 0, pageSize: total || 1, total, onPageSizeChange: () => {} } } : {}),
  });
  const action = url ? actions.find((candidate) => candidate.id === "export") : undefined;
  return {
    button: action ? (
      <Button type="button" variant="outline" size="sm" onClick={() => action.onSelect()}>
        Export trace
      </Button>
    ) : null,
    dialog: url ? dialog : null,
  };
}
