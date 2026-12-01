import { MultiSelect, type MultiSelectOption } from "@flanksource/clicky-ui";
import { useMemo } from "react";
import { useConnectionRows } from "./connectionRowsQuery";
import { useConnectionSelection } from "./connectionSelection";
import { connectionFilterOptions } from "./profileConnectionFilter";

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
