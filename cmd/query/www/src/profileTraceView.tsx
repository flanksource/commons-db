import {
  ExplorerNavPortal,
  useRouter,
  type DataTableMenuAction,
  type ResultRenderContext,
} from "@flanksource/clicky-ui";
import { OtelTraceTable } from "@flanksource/clicky-ui/data";
import { useOpenTrace } from "./profileOpenTrace";
import { mountedRoute } from "./mount";
import { useHostedTraceTitle } from "./sourceBreadcrumb";
import { traceViewHref } from "./profileTraceLink";

/**
 * Links to the trace view of the profile on screen. The href is the mounted
 * URL, so it survives a reload and a copy; a plain click follows it in place
 * through the router instead of loading the page again.
 */
export function useTraceLinks() {
  const { navigate, pathname } = useRouter();
  const route = (trace: string) => traceViewHref({ pathname, search: window.location.search, trace });
  return {
    href: (trace: string) => mountedRoute(route(trace)),
    follow: (event: MouseEvent, trace: string) => {
      if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      event.preventDefault();
      navigate(route(trace));
    },
  };
}

export function TraceIdLink({ trace }: { trace: string }) {
  const links = useTraceLinks();
  return (
    <a
      href={links.href(trace)}
      className="text-primary hover:underline"
      onClick={(event) => {
        // The cell sits in a row that opens its details on click.
        event.stopPropagation();
        links.follow(event.nativeEvent, trace);
      }}
    >
      {trace}
    </a>
  );
}

/**
 * One trace of a span profile that is shown as a table. The listing stays on
 * the route (`?trace=` rides beside its filters), and the spans come from the
 * profile's own endpoint scoped to the trace — the same open-trace path a
 * traces-render profile uses, so there is one trace viewer to maintain.
 */
export function ProfileTraceView({
  context,
  menuActions,
  trace,
}: {
  context: ResultRenderContext;
  menuActions: DataTableMenuAction[];
  trace: string;
}) {
  const { navigate, pathname } = useRouter();
  const span = new URLSearchParams(window.location.search).get("span") ?? undefined;
  const openTrace = useOpenTrace(context.response, trace);
  const hostedTitle = useHostedTraceTitle();
  const href = (nextTrace?: string, nextSpan?: string) =>
    traceViewHref({ pathname, search: window.location.search, trace: nextTrace, span: nextSpan });
  const filters = context.filterConfig;
  return (
    <OtelTraceTable
      menuActions={menuActions}
      spans={[]}
      selectedTraceId={trace}
      {...(span ? { selectedSpanId: span } : {})}
      traceHref={href}
      renderTraceTitle={hostedTitle ?? ((title) => <ExplorerNavPortal parentHref={href()}>{title}</ExplorerNavPortal>)}
      onSelectTrace={(next) => navigate(href(next))}
      onSelectSpan={(next) => navigate(href(trace, next), { replace: true })}
      {...(openTrace ? { openTrace } : {})}
      {...(filters?.filters ? { externalFilters: filters.filters } : {})}
      {...(filters?.search ? { externalSearch: filters.search } : {})}
    />
  );
}
