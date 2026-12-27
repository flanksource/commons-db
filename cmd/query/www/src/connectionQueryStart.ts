import { withKubernetesWorkloadTarget, type BrowserDescriptor } from "@flanksource/clicky-ui/profiles";
import type { QuerySelection } from "./connectionQueryBrowserState";

/** What the query browser opens with. */
export type QueryStart = QuerySelection & { database?: string };

/** Points a connection's query browser at one of its databases, indexes or namespaces. */
export function queryStart({ target }: BrowserDescriptor, within: string | undefined): QueryStart {
  if (!within) return {};
  if (target?.kind === "index") return { options: { [target.option]: within } };
  if (target?.kind === "kubernetes-workload") return { query: withKubernetesWorkloadTarget(`${within}/`) };
  return { database: within };
}

const offered = new Map<string, QueryStart>();

/** Leaves a query for the connection's editor, which is about to be opened on a page of its own. */
export const offerQuery = (connectionId: string, start: QueryStart) => void offered.set(connectionId, start);

/** The query left for the connection's editor. */
export const offeredQuery = (connectionId: string) => offered.get(connectionId);

/** Forgets it, once the editor holds it. */
export const takeQuery = (connectionId: string) => void offered.delete(connectionId);
