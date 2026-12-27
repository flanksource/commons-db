import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { mountPath } from "./mount";
import type { Workspace } from "./workspacesModel";

export const WORKSPACES_QUERY_KEY = ["connection-workspaces"] as const;
const workspacesUrl = `${mountPath}/api/v1/connections/workspaces`;

async function readWorkspaces(init?: RequestInit): Promise<Workspace[]> {
  const response = await fetch(workspacesUrl, init);
  if (!response.ok) {
    throw new Error((await response.text()).trim() || `Unable to list data sources: ${response.status}`);
  }
  return ((await response.json()) as { workspaces: Workspace[] }).workspaces;
}

/** Every workspace, from what is already known: listing contacts no backend. */
export function useWorkspaces() {
  // Kept until something changes it: a refetch would drop the reasons the last
  // discovery gave for the connections it could not read.
  return useQuery({ queryKey: WORKSPACES_QUERY_KEY, queryFn: () => readWorkspaces(), staleTime: Infinity });
}

/** Asks the named connections' backends for their host and tools. */
export function useDiscoverWorkspaces() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (request: { ids: string[]; refresh?: boolean }) =>
      readWorkspaces({
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(request),
      }),
    onSuccess: (workspaces) => client.setQueryData(WORKSPACES_QUERY_KEY, workspaces),
  });
}
