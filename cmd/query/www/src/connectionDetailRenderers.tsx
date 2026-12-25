import type {
  EntityDetailBodyRenderContext,
  EntityDetailHeaderRenderContext,
} from "@flanksource/clicky-ui";
import type { ConnectionProfileActionRenderer } from "@flanksource/clicky-ui/profiles";
import type { ReactNode } from "react";
import { ConnectionBrowser, type ConnectionLogsView } from "./connectionBrowser";
import { ConnectionInfoHeader } from "./connectionInfoHeader";

export function connectionDetailBodyRenderer(
  context: EntityDetailBodyRenderContext,
  options: { renderProfileAction?: ConnectionProfileActionRenderer; logs: ConnectionLogsView },
): ReactNode {
  if (context.surfaceKey !== "connection") return context.defaultView;
  const connectionName =
    typeof context.entity?.name === "string" ? context.entity.name : context.id;
  const namespace = typeof context.entity?.namespace === "string" ? context.entity.namespace : undefined;
  return (
    <ConnectionBrowser
      key={context.id}
      id={context.id}
      connectionName={connectionName}
      namespace={namespace}
      fallback={context.defaultView}
      renderProfileAction={options.renderProfileAction}
      logs={options.logs}
    />
  );
}

export function connectionDetailHeaderRenderer(
  context: EntityDetailHeaderRenderContext,
): ReactNode {
  if (context.surfaceKey !== "connection") return context.defaultHeader;
  return (
    <ConnectionInfoHeader
      id={context.id}
      icon={context.icon}
      fallbackName={context.title}
    />
  );
}
