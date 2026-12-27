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
