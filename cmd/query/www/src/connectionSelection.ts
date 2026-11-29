import { useCallback, useSyncExternalStore } from "react";

/**
 * Connection choices the reader makes, kept in localStorage so they outlive the
 * tab and are shared by every surface that reads them. Each entry is a
 * connection reference as a profile's `provider.connection` spells it
 * (`connection://ns/name`). Two choices live here:
 *
 * - the global selection, which narrows the profiles the explorer lists;
 * - a per-profile source, the connection one profile runs against instead of the
 *   one it stores.
 */
export const CONNECTION_SELECTION_STORAGE_KEY = "query:connection-selection";

export function profileSourceStorageKey(profile: string): string {
  return `query:profile-source:${profile}`;
}

const EMPTY: string[] = [];
const listeners = new Set<() => void>();
const cache = new Map<string, { raw: string | null; value: string[] }>();

function parseList(raw: string | null): string[] {
  if (raw === null) return EMPTY;
  const parsed: unknown = JSON.parse(raw);
  if (!Array.isArray(parsed) || parsed.some((entry) => typeof entry !== "string")) {
    throw new Error(`expected a JSON list of connection references, got ${raw}`);
  }
  return parsed as string[];
}

function readList(key: string): string[] {
  const raw = window.localStorage.getItem(key);
  const cached = cache.get(key);
  if (cached && raw === cached.raw) return cached.value;
  let value: string[];
  try {
    value = parseList(raw);
    cache.set(key, { raw, value });
  } catch (error) {
    // A hand-edited or truncated preference must not take the whole explorer
    // down on every load. An empty list is the documented "no choice" state, so
    // the bad value is dropped, loudly, and the reader picks again.
    console.warn(`discarding unreadable ${key}`, error);
    window.localStorage.removeItem(key);
    value = EMPTY;
    cache.set(key, { raw: null, value });
  }
  return value;
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  const onStorage = () => listener();
  window.addEventListener("storage", onStorage);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", onStorage);
  };
}

function writeList(key: string, next: string[]): void {
  if (next.length === 0) window.localStorage.removeItem(key);
  else window.localStorage.setItem(key, JSON.stringify(next));
  listeners.forEach((listener) => listener());
}

function usePersistedList(key: string): readonly [string[], (next: string[]) => void] {
  const read = useCallback(() => readList(key), [key]);
  const list = useSyncExternalStore(subscribe, read, () => EMPTY);
  const setList = useCallback((next: string[]) => writeList(key, next), [key]);
  return [list, setList] as const;
}

/** The globally selected connection references and a setter that persists the next list. */
export function useConnectionSelection(): readonly [string[], (next: string[]) => void] {
  return usePersistedList(CONNECTION_SELECTION_STORAGE_KEY);
}

/**
 * The connection one profile is run against, or undefined while it runs against
 * the one it stores. Setting undefined resets to the stored connection.
 */
export function useProfileSource(profile: string): readonly [string | undefined, (next: string | undefined) => void] {
  const [list, setList] = usePersistedList(profileSourceStorageKey(profile));
  const setSource = useCallback((next: string | undefined) => setList(next === undefined ? [] : [next]), [setList]);
  return [list[0], setSource] as const;
}
