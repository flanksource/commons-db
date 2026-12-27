import type { FilterBarFilter } from "@flanksource/clicky-ui";
import type { TraceFilters, TraceProperty, TraceSchema } from "./connectionTraceApi";

type FilterOptions = {
  schema: TraceSchema;
  filters: TraceFilters;
  onChange: (change: TraceFilters) => void;
  disabled: boolean;
  databases: readonly string[];
};

/** A filter bar control for each property of the schema, typed by it. */
export function traceFilters({ schema, filters, onChange, disabled, databases }: FilterOptions): FilterBarFilter[] {
  const names = schema["x-order"] ?? Object.keys(schema.properties);
  return names.map((name) => {
    const property = schema.properties[name];
    if (!property) throw new Error(`the trace schema orders ${name}, which it does not define`);
    return traceFilter({
      name,
      property,
      // Clearing one that has a default returns to it, as the server would.
      value: filters[name] || property.default || "",
      onChange: (value) => onChange({ [name]: value }),
      disabled,
      databases,
    });
  });
}

function traceFilter({ name, property, value, onChange, disabled, databases }: {
  name: string;
  property: TraceProperty;
  value: string | string[];
  onChange: (value: string | string[]) => void;
  disabled: boolean;
  databases: readonly string[];
}): FilterBarFilter {
  const shared = {
    key: name,
    label: property.title ?? name,
    disabled,
    ...(property.description ? { description: property.description } : {}),
  };
  if (property.type === "array") {
    const selected = Array.isArray(value) ? value : [];
    return {
      ...shared,
      kind: "multi",
      allowCustomValue: true,
      options: (property.items?.enum ?? []).map((option) => ({ value: option, label: option })),
      // The server reads a leading ! as leaving the value out.
      value: Object.fromEntries(selected.map((entry) => (entry.startsWith("!") ? [entry.slice(1), "exclude" as const] : [entry, "include" as const]))),
      onChange: (next) => onChange(Object.entries(next).map(([entry, mode]) => (mode === "exclude" ? `!${entry}` : entry))),
    };
  }
  if (property.format === "duration") {
    return {
      ...shared,
      kind: "fixed-duration",
      value: typeof value === "string" ? value : "",
      onChange,
      ...(property["x-suggestions"] ? { presets: property["x-suggestions"] } : {}),
    };
  }
  const choices = property["x-options"] === "databases" ? databases : (property["x-suggestions"] ?? []);
  return {
    ...shared,
    kind: "lookup",
    allowCustomValue: true,
    options: choices.map((choice) => ({ value: choice, label: choice })),
    value: typeof value === "string" ? value : "",
    onChange,
    ...(property["x-options"] === "databases" ? { placeholder: "Connection default" } : {}),
  };
}
