import { MultiSelect, type MultiSelectOption } from "@flanksource/clicky-ui";
import { useMemo } from "react";
import { useConnectionRows, type ConnectionRow } from "./connectionRowsQuery";
import { useConnectionSelection } from "./connectionSelection";
import { connectionReference } from "./profileConnectionFilter";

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

export function ConnectionFilterView({
  options,
  selected,
  onChange,
}: {
  options: MultiSelectOption[];
  selected: string[];
  onChange: (next: string[]) => void;
}) {
  return (
    <MultiSelect
      options={options}
      value={selected}
      onChange={onChange}
      placeholder="All connections"
      ariaLabel="Show profiles for connections"
      className="w-52"
    />
  );
}

/**
 * The global connection selection, in the top bar: narrows the sidebar's
 * profiles to those running against the chosen connections, persisted in
 * localStorage. Empty means every profile.
 */
export function ConnectionFilter() {
  const [selected, setSelected] = useConnectionSelection();
  const connections = useConnectionRows();
  const options = useMemo(() => connectionFilterOptions(connections.data ?? []), [connections.data]);
  const failure = connections.error;
  if (failure) {
    return (
      <span role="alert" className="text-xs text-destructive" title={String(failure)}>
        Connection filter unavailable
      </span>
    );
  }
  return <ConnectionFilterView options={options} selected={selected} onChange={setSelected} />;
}
