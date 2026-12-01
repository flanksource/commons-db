/**
 * Runs the current profile's query again, and the trace open beside it. A
 * relative time range (now-1h) is resolved when the query runs, so this is how
 * the rows that arrived since the page loaded come in without a reload.
 */

import { useIsFetching, useQueryClient } from "@tanstack/react-query";
import { Button, Icon } from "@flanksource/clicky-ui";
import { UiRefresh } from "@flanksource/clicky-ui/icons";

// clicky-ui's list query and this app's open-trace queries; the key prefixes the
// app's own mutations already invalidate.
const REFRESHED = [["operation-list"], ["open-trace"]];

export function RefreshButton() {
  const queryClient = useQueryClient();
  const fetching = useIsFetching({ queryKey: REFRESHED[0] }) > 0;
  return (
    <Button
      type="button"
      variant="ghost"
      size="icon"
      className="size-7"
      aria-label="Refresh"
      title="Refresh: run the query again"
      disabled={fetching}
      onClick={() =>
        void Promise.all(REFRESHED.map((queryKey) => queryClient.invalidateQueries({ queryKey })))
      }
    >
      <Icon icon={UiRefresh} className={fetching ? "size-4 animate-spin" : "size-4"} />
    </Button>
  );
}
