import { Icon, Select, useRouter } from "@flanksource/clicky-ui";
import { UiDatabase } from "@flanksource/clicky-ui/icons";
import { useMemo } from "react";
import { connectionFilterOptions } from "./connectionFilter";
import { useConnectionRows, type ConnectionRow } from "./connectionRowsQuery";
import { useProfileSource } from "./connectionSelection";
import { effectiveProfileConnection, findConnectionRow } from "./profileConnectionFilter";
import { profileForSurface, type ProfileDocument } from "./reconcileModel";
import { useProfiles } from "./profilesQuery";

const REFERENCE_SCHEME = "connection://";

const referenceName = (reference: string) => reference.slice(REFERENCE_SCHEME.length);

/**
 * The stored connection a profile surface runs against, as a `connection://`
 * reference. An inline DSN is not a source crumb: it is not a stored connection
 * to link to and may carry credentials, so it is never shown.
 */
export function profileSourceReference(
  surfaceKey: string,
  profiles: readonly ProfileDocument[],
): string | undefined {
  const document = profileForSurface([...profiles], surfaceKey);
  const reference = document ? effectiveProfileConnection(document, profiles) : undefined;
  return reference?.startsWith(REFERENCE_SCHEME) ? reference : undefined;
}

/**
 * The connection types the profile's effective provider can run against, as the
 * server derives them for the list (`connectionTypes`); empty when the provider
 * takes no stored connection, in which case the source cannot be changed.
 */
export function profileConnectionTypes(surfaceKey: string, profiles: readonly ProfileDocument[]): string[] {
  const types = profileForSurface([...profiles], surfaceKey)?.connectionTypes;
  return Array.isArray(types) ? (types as string[]) : [];
}

/** The connections of a type the provider takes, as `{ value: canonical reference, label }`. */
export function compatibleConnectionOptions(
  rows: readonly ConnectionRow[],
  types: readonly string[],
): Array<{ value: string; label: string }> {
  return connectionFilterOptions(rows.filter((row) => row.type !== undefined && types.includes(row.type))).map(
    (option) => ({ value: option.value, label: String(option.label) }),
  );
}

const CHIP_CLASS =
  "inline-flex min-w-0 max-w-48 items-center gap-1 rounded-md border border-border px-1.5 py-0.5 text-xs text-muted-foreground";

export function ProfileSourceView({
  reference,
  connectionId,
}: {
  reference: string;
  connectionId?: string | undefined;
}) {
  const { renderLink } = useRouter();
  const content = (
    <>
      <Icon icon={UiDatabase} className="size-3 shrink-0" />
      <span className="truncate">{referenceName(reference)}</span>
    </>
  );
  if (!connectionId) {
    return (
      <span className={CHIP_CLASS} title={`No stored connection matches ${reference}`}>
        {content}
      </span>
    );
  }
  return renderLink({
    key: "profile-source",
    to: `/connection/${encodeURIComponent(connectionId)}`,
    className: `${CHIP_CLASS} transition-colors hover:bg-accent hover:text-accent-foreground`,
    title: `Source connection ${reference}`,
    children: content,
  });
}

/**
 * Picks the connection one profile runs against. The empty value is the
 * connection the profile stores, labelled "(stored)"; choosing anything else is
 * an override, flagged on the control and undone by its reset button. A chosen
 * connection that no longer exists stays listed as "not found" so the failing
 * run is explained rather than the choice vanishing.
 */
export function ProfileSourceSelect({
  stored,
  value,
  options,
  onChange,
}: {
  stored: string | undefined;
  value: string | undefined;
  options: Array<{ value: string; label: string }>;
  onChange: (next: string | undefined) => void;
}) {
  const storedName = stored ? referenceName(stored) : undefined;
  const choices = [
    { value: "", label: storedName ? `${storedName} (stored)` : "Stored connection" },
    ...options,
    ...(value && !options.some((option) => option.value === value)
      ? [{ value, label: `${value} (not found)` }]
      : []),
  ];
  const resetLabel = storedName ? `Reset to stored connection (${storedName})` : "Reset to stored connection";
  return (
    <div
      {...(value ? { "data-source-override": "true" } : {})}
      className={`inline-flex w-44 items-center rounded-md ${value ? "ring-2 ring-primary" : ""}`}
    >
      <Select
        aria-label="Source connection"
        title={value ? `Running against ${value}, not the stored connection` : "Source connection"}
        className="h-7 text-xs"
        value={value ?? ""}
        options={choices}
        clearable
        clearLabel={resetLabel}
        onClear={() => onChange(undefined)}
        onChange={(event) => onChange(event.target.value === "" ? undefined : event.target.value)}
      />
    </div>
  );
}

/**
 * The profile's source connection, beside its title in the top bar: a picker of
 * compatible connections when the provider takes one, else a link to the stored
 * connection. The choice persists per profile and is sent as `__connection` on
 * its runs (see App's `surfaceLockedValues`).
 */
export function ProfileSourceCrumb({ surfaceKey }: { surfaceKey: string }) {
  const profiles = useProfiles();
  const connections = useConnectionRows();
  const [source, setSource] = useProfileSource(surfaceKey);
  const stored = profiles.data ? profileSourceReference(surfaceKey, profiles.data) : undefined;
  const types = profiles.data ? profileConnectionTypes(surfaceKey, profiles.data) : [];
  const options = useMemo(() => compatibleConnectionOptions(connections.data ?? [], types), [connections.data, types.join(",")]);
  if (types.length > 0) {
    return <ProfileSourceSelect stored={stored} value={source} options={options} onChange={setSource} />;
  }
  if (!stored) return null;
  const connection = connections.data ? findConnectionRow(stored, connections.data) : undefined;
  return <ProfileSourceView reference={stored} connectionId={connection?.id} />;
}
