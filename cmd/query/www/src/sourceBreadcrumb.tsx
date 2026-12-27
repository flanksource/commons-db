import { ExplorerNavPortal, Icon, useRouter } from "@flanksource/clicky-ui";
import { UiChevronRight } from "@flanksource/clicky-ui/icons";
import { createContext, useCallback, useContext, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { SOURCES_PAGE } from "./workspacesModel";

/** Set by a host whose breadcrumb already takes an open trace's title. */
const HostedTraceTitle = createContext<((title: ReactNode) => ReactNode) | null>(null);

export const useHostedTraceTitle = () => useContext(HostedTraceTitle);

/** Set by a host whose top bar takes a tool's own controls, beside its actions. */
const HostedToolActions = createContext<((actions: ReactNode) => ReactNode) | null>(null);

export const useHostedToolActions = () => useContext(HostedToolActions);

/** An element of the top bar, and what renders into it once it is there. */
function useSlot() {
  const [slot, setSlot] = useState<HTMLElement | null>(null);
  return [setSlot, useCallback((node: ReactNode) => (slot ? createPortal(node, slot) : null), [slot])] as const;
}

/**
 * The top bar of an open data source: the host, the tool or view being read and,
 * once a trace is open, its title, with the tool leading back to the listing.
 * Only one breadcrumb can own the top bar, so trace views below hand their title
 * to this one, and a tool may add its own controls before the actions.
 */
export function SourceBreadcrumb({ host, title, actions, children }: { host: string; title: string; actions?: ReactNode; children: ReactNode }) {
  const { pathname, renderLink } = useRouter();
  const [titleSlot, placeTitle] = useSlot();
  const [actionsSlot, placeActions] = useSlot();
  const params = new URLSearchParams(window.location.search);
  const traced = params.has("trace");
  params.delete("trace");
  params.delete("span");
  return (
    <>
      <ExplorerNavPortal parentHref={`/${SOURCES_PAGE}`}>
        <span className={`${traced ? "max-w-32" : "max-w-72"} shrink-0 truncate text-sm text-muted-foreground`} title={host}>{host}</span>
        <Icon icon={UiChevronRight} className="shrink-0 text-muted-foreground" />
        {traced ? (
          <>
            {renderLink({
              to: `${pathname}?${params}`,
              className: "shrink-0 text-sm text-muted-foreground hover:text-foreground hover:underline",
              children: title,
            })}
            <Icon icon={UiChevronRight} className="shrink-0 text-muted-foreground" />
            <div ref={titleSlot} className="flex min-w-0 flex-1 items-center gap-density-2" />
          </>
        ) : (
          <span className="min-w-0 flex-1 truncate text-sm font-semibold">{title}</span>
        )}
        <div className="flex shrink-0 items-center gap-2">
          <div ref={actionsSlot} className="flex items-center gap-2 empty:hidden" />
          {actions}
        </div>
      </ExplorerNavPortal>
      <HostedTraceTitle.Provider value={placeTitle}>
        <HostedToolActions.Provider value={placeActions}>{children}</HostedToolActions.Provider>
      </HostedTraceTitle.Provider>
    </>
  );
}
