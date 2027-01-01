import type { ReactNode } from "react";
import { SegmentedControl } from "@flanksource/clicky-ui/components";

/** A search and the choices beside it. */
export interface Filters { hint: string; text: string; search: (text: string) => void; choices: [string, string][]; chosen: string; choose: (id: string) => void; action?: ReactNode }

/** The filters as the search and the toolbar of a DataTable. */
export const searchOf = ({ hint, text, search }: Filters) => ({ value: text, onChange: search, placeholder: hint, ariaLabel: hint });
export const barOf = ({ choices, chosen, choose, action }: Filters) => ({
  className: "max-sm:flex-wrap",
  children: (
    <>
      {choices.length > 0 && <SegmentedControl aria-label="Show" size="sm" wrap className="max-sm:order-last max-sm:basis-full" value={chosen} onChange={choose} options={choices.map(([id, label]) => ({ id, label }))} />}
      {action}
    </>
  ),
});
