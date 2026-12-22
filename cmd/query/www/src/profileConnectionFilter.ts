import type { ClickySurface, MultiSelectOption } from "@flanksource/clicky-ui";
import type { ConnectionRow } from "./connectionRowsQuery";
import { profileForSurface, profileSlug, type ProfileDocument } from "./reconcileModel";

const PROFILE_SURFACE_PREFIX = "profile-";

/** The reference a profile's `provider.connection` uses for a stored connection. */
export function connectionReference(connection: { name: string; namespace?: string | undefined }): string {
  return `connection://${connection.namespace ? `${connection.namespace}/` : ""}${connection.name}`;
}

const REFERENCE_SCHEME = "connection://";

/** One option per stored connection, valued by the reference a profile's provider uses. */
export function connectionFilterOptions(rows: readonly ConnectionRow[]): MultiSelectOption[] {
  const byReference = new Map<string, MultiSelectOption>();
  for (const row of rows) {
    const value = connectionReference(row);
    if (byReference.has(value)) continue;
    byReference.set(value, {
      value,
      label: value.replace(/^connection:\/\//, ""),
      ...(row.type ? { description: row.type } : {}),
    });
  }
  return [...byReference.values()].sort((a, b) =>
    String(a.label).localeCompare(String(b.label), undefined, { sensitivity: "base" }),
  );
}

/**
 * The stored connection a reference names, or undefined when none does. It
 * follows the server's lookup in context/connection.go: a UUID names a row by
 * id, `ns/name` names one exactly, and a bare name matches by name alone (names
 * are unique but for a global layer shadowing a namespaced one, where the
 * un-namespaced row wins). Profiles overwhelmingly use the bare form, so
 * comparing reference strings directly would match almost nothing.
 */
export function findConnectionRow(
  reference: string,
  connections: readonly ConnectionRow[],
): ConnectionRow | undefined {
  const byId = connections.find((row) => row.id === reference);
  if (byId) return byId;
  if (!reference.startsWith(REFERENCE_SCHEME)) return undefined;
  const path = reference.slice(REFERENCE_SCHEME.length);
  const slash = path.indexOf("/");
  const [namespace, name] = slash < 0 ? [undefined, path] : [path.slice(0, slash), path.slice(slash + 1)];
  const named = connections.filter((row) => row.name === name);
  return namespace === undefined
    ? (named.find((row) => !row.namespace) ?? named[0])
    : named.find((row) => (row.namespace ?? "") === namespace);
}

/** `findConnectionRow`, as the canonical reference the connection filter selects by. */
export function resolveConnectionReference(
  reference: string,
  connections: readonly ConnectionRow[],
): string | undefined {
  const row = findConnectionRow(reference, connections);
  return row ? connectionReference(row) : undefined;
}

function documentName(document: ProfileDocument): string {
  return typeof document.profile === "string" ? document.profile : "";
}

function ownConnection(document: ProfileDocument): string {
  const provider = document.provider as { connection?: unknown } | undefined;
  return typeof provider?.connection === "string" ? provider.connection : "";
}

function imports(document: ProfileDocument): string[] {
  return Array.isArray(document.imports) ? (document.imports as string[]) : [];
}

/**
 * The connection a profile actually runs against: its own `provider.connection`,
 * else the last one an import supplies. This mirrors the server's Resolve in
 * cmd/query/profiles/resolver.go, where a non-empty overlay connection replaces
 * the one it is layered on, so a profile that only imports a base is listed with
 * the connection that base names. A profile whose imports cannot be resolved (a
 * missing profile, a cycle) runs nowhere and so has none — the same rule the
 * server applies when it filters the profile list by connection.
 */
export function effectiveProfileConnection(
  document: ProfileDocument,
  profiles: readonly ProfileDocument[],
  path: readonly string[] = [],
): string | undefined {
  const name = documentName(document);
  if (path.includes(name)) return undefined;
  let connection = "";
  for (const importedName of imports(document)) {
    const imported = profiles.find((candidate) => documentName(candidate) === importedName);
    if (!imported) return undefined;
    connection = effectiveProfileConnection(imported, profiles, [...path, name]) ?? connection;
  }
  return ownConnection(document) || connection || undefined;
}

export type ProfileParam = { name?: string; role?: string; type?: string };

/**
 * The parameters a profile actually takes: those its imports supply, each
 * overlaid by name with its own, as mergeParams does in
 * cmd/query/profiles/resolver.go.
 */
export function effectiveProfileParams(
  document: ProfileDocument,
  profiles: readonly ProfileDocument[],
  path: readonly string[] = [],
): ProfileParam[] {
  const name = documentName(document);
  if (path.includes(name)) return [];
  const merged = new Map<string, ProfileParam>();
  const overlay = (params: readonly ProfileParam[]) => {
    for (const param of params) if (param.name) merged.set(param.name, { ...merged.get(param.name), ...param });
  };
  for (const importedName of imports(document)) {
    const imported = profiles.find((candidate) => documentName(candidate) === importedName);
    if (imported) overlay(effectiveProfileParams(imported, profiles, [...path, name]));
  }
  overlay(Array.isArray(document.params) ? (document.params as ProfileParam[]) : []);
  return [...merged.values()];
}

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
  const wanted = new Set(types);
  return connectionFilterOptions(rows.filter((row) => row.type !== undefined && wanted.has(row.type))).map(
    (option) => ({ value: option.value, label: String(option.label) }),
  );
}

/**
 * Builds the sidebar filter for the global connection selection. Only profile
 * surfaces are narrowed; every other surface (connections, schedule, sessions)
 * always stays listed. An empty selection keeps everything.
 */
export function profileConnectionSurfaceFilter({
  profiles,
  connections,
  selected,
}: {
  profiles: readonly ProfileDocument[];
  connections: readonly ConnectionRow[];
  selected: readonly string[];
}): (surface: ClickySurface) => boolean {
  if (selected.length === 0) return () => true;
  const chosen = new Set(selected);
  const bySlug = new Map(profiles.map((document) => [profileSlug(documentName(document)), document]));
  return (surface) => {
    if (!surface.key.startsWith(PROFILE_SURFACE_PREFIX) || surface.key === "profiles") return true;
    const document = bySlug.get(surface.key.slice(PROFILE_SURFACE_PREFIX.length));
    const reference = document ? effectiveProfileConnection(document, profiles) : undefined;
    const connection = reference === undefined ? undefined : resolveConnectionReference(reference, connections);
    return connection !== undefined && chosen.has(connection);
  };
}
