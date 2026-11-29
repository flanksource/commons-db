import { useQuery } from "@tanstack/react-query";
import { mountPath } from "./mount";

/** The fields of a stored connection the explorer's own chrome reads. */
export type ConnectionRow = { id?: string; name: string; namespace?: string; type?: string; layer?: string };

export const CONNECTION_ROWS_QUERY_KEY = ["connection-rows"] as const;

async function fetchConnectionRows(): Promise<ConnectionRow[]> {
  const response = await fetch(`${mountPath}/api/v1/connection`, { headers: { Accept: "application/json" } });
  if (!response.ok) throw new Error(`Unable to list connections: ${response.status}`);
  return (await response.json()) as ConnectionRow[];
}

/** Every stored connection, shared by the connection filter and the profile source crumb. */
export function useConnectionRows() {
  return useQuery({ queryKey: CONNECTION_ROWS_QUERY_KEY, queryFn: fetchConnectionRows });
}
