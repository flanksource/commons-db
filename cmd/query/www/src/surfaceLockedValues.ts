import { isProfileSurface } from "./profileUpdateOperation";

/** The reserved query param that runs one profile against a different connection (cmd/query/profiles/connection_override.go). */
export const CONNECTION_OVERRIDE_PARAM = "__connection";

/**
 * The values the host pins on a surface's requests. The Profiles list is
 * narrowed by the global connection selection (its `connection` list filter);
 * a profile's runs carry the source the reader chose for it, if any. Everything
 * else is left alone.
 */
export function surfaceLockedValues({
  surfaceKey,
  selected,
  source,
}: {
  surfaceKey: string;
  selected: readonly string[];
  source: string | undefined;
}): Record<string, string> | undefined {
  if (surfaceKey === "profiles") return selected.length > 0 ? { connection: selected.join(",") } : undefined;
  if (isProfileSurface(surfaceKey) && source) return { [CONNECTION_OVERRIDE_PARAM]: source };
  return undefined;
}
