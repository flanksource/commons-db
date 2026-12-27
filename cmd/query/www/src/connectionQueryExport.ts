import { downloadFollowed, type QueryBrowserExportRequest } from "@flanksource/clicky-ui";
import { fetchJSON } from "@flanksource/clicky-ui/profiles";

/**
 * Downloads the file the server writes for request, as the browser's own download: the query is posted
 * first, for a link that serves its rows once. Settles when the file is written, failing with the
 * server's reason.
 */
export async function downloadExport(
  url: string,
  request: QueryBrowserExportRequest,
  onProgress: (rows: number) => void,
): Promise<void> {
  const { id } = await fetchJSON<{ id: string }>(url, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(request),
  });
  await downloadFollowed({ url: `${url}/${id}`, statusUrl: `${url}/${id}/status` }, onProgress);
}
