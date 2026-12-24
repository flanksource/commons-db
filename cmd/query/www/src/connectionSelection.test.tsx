/** @vitest-environment jsdom */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  CONNECTION_SELECTION_STORAGE_KEY,
  profileSourceStorageKey,
  useConnectionSelection,
  useProfileSource,
} from "./connectionSelection";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Hook = ReturnType<typeof useConnectionSelection>;

const mounted: Root[] = [];

function renderHook(): { result: { current: Hook }; rerender: () => void; unmount: () => void } {
  const result = { current: undefined as unknown as Hook };
  function Probe() {
    result.current = useConnectionSelection();
    return null;
  }
  const root = createRoot(document.createElement("div"));
  mounted.push(root);
  act(() => root.render(<Probe />));
  return {
    result,
    rerender: () => act(() => root.render(<Probe />)),
    unmount: () => act(() => root.unmount()),
  };
}

const os = "connection://OS";
const gavel = "connection://gavel";

describe("useConnectionSelection", () => {
  beforeEach(() => window.localStorage.clear());
  afterEach(() => {
    vi.restoreAllMocks();
    for (const root of mounted.splice(0)) act(() => root.unmount());
  });

  it("starts empty when nothing was stored", () => {
    const { result } = renderHook();
    expect(result.current[0]).toEqual([]);
  });

  it("persists the selection to localStorage and restores it on a fresh mount", () => {
    const first = renderHook();
    act(() => first.result.current[1]([os, gavel]));
    expect(JSON.parse(window.localStorage.getItem(CONNECTION_SELECTION_STORAGE_KEY) ?? "null")).toEqual([os, gavel]);
    first.unmount();

    const second = renderHook();
    expect(second.result.current[0]).toEqual([os, gavel]);
  });

  it("updates every mounted consumer when one of them changes the selection", () => {
    const filter = renderHook();
    const picker = renderHook();
    act(() => picker.result.current[1]([gavel]));
    expect(filter.result.current[0]).toEqual([gavel]);
  });

  it("returns a stable array between renders while the selection is unchanged", () => {
    window.localStorage.setItem(CONNECTION_SELECTION_STORAGE_KEY, JSON.stringify([os]));
    const { result, rerender } = renderHook();
    const before = result.current[0];
    rerender();
    expect(result.current[0]).toBe(before);
  });

  it("follows a change made in another tab", () => {
    const { result } = renderHook();
    act(() => {
      window.localStorage.setItem(CONNECTION_SELECTION_STORAGE_KEY, JSON.stringify([os]));
      window.dispatchEvent(new StorageEvent("storage", { key: CONNECTION_SELECTION_STORAGE_KEY }));
    });
    expect(result.current[0]).toEqual([os]);
  });

  it("clears an unreadable stored value, with a warning, instead of bricking the app", () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    window.localStorage.setItem(CONNECTION_SELECTION_STORAGE_KEY, "{not json");
    const { result } = renderHook();
    expect(result.current[0]).toEqual([]);
    expect(window.localStorage.getItem(CONNECTION_SELECTION_STORAGE_KEY)).toBeNull();
    expect(warn).toHaveBeenCalledWith(expect.stringContaining(CONNECTION_SELECTION_STORAGE_KEY), expect.anything());
  });

  describe("useProfileSource", () => {
    function renderSource(profile: string) {
      const result = { current: undefined as unknown as ReturnType<typeof useProfileSource> };
      function Probe() {
        result.current = useProfileSource(profile);
        return null;
      }
      const root = createRoot(document.createElement("div"));
      mounted.push(root);
      act(() => root.render(<Probe />));
      return result;
    }

    beforeEach(() => window.history.replaceState(null, "", "/Logs?namespace=tenant-a#rows"));

    it("puts the chosen source in the URL beside the filters, and takes it out on reset", () => {
      const logs = renderSource("Logs");
      act(() => logs.current[1](os));
      expect(window.location.pathname + window.location.hash).toBe("/Logs#rows");
      expect(Object.fromEntries(new URLSearchParams(window.location.search))).toEqual({
        namespace: "tenant-a",
        __connection: os,
      });

      act(() => logs.current[1](undefined));
      expect(window.location.search).toBe("?namespace=tenant-a");
    });

    it("runs against the source a link names, without replacing the reader's own choice", () => {
      window.localStorage.setItem(profileSourceStorageKey("Logs"), JSON.stringify([os]));
      window.history.replaceState(null, "", `/Logs?__connection=${encodeURIComponent(gavel)}`);
      expect(renderSource("Logs").current[0]).toBe(gavel);
      expect(window.localStorage.getItem(profileSourceStorageKey("Logs"))).toBe(JSON.stringify([os]));
    });

    it("is undefined until a source is chosen, then persists per profile", () => {
      const logs = renderSource("Logs");
      const spans = renderSource("Spans");
      expect(logs.current[0]).toBeUndefined();

      act(() => logs.current[1](os));
      expect(logs.current[0]).toBe(os);
      expect(spans.current[0]).toBeUndefined();
      expect(window.localStorage.getItem(profileSourceStorageKey("Logs"))).toBe(JSON.stringify([os]));
    });

    it("resets to the stored connection by clearing the key", () => {
      const logs = renderSource("Logs");
      act(() => logs.current[1](os));
      act(() => logs.current[1](undefined));
      expect(logs.current[0]).toBeUndefined();
      expect(window.localStorage.getItem(profileSourceStorageKey("Logs"))).toBeNull();
    });

    it("does not disturb the global selection", () => {
      const global = renderHook();
      const logs = renderSource("Logs");
      act(() => logs.current[1](os));
      expect(global.result.current[0]).toEqual([]);
    });
  });

  it("rejects a stored value that is not a list of strings", () => {
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    window.localStorage.setItem(CONNECTION_SELECTION_STORAGE_KEY, JSON.stringify({ os: true }));
    const { result } = renderHook();
    expect(result.current[0]).toEqual([]);
  });
});
