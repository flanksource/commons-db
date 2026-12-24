import { Badge, Button } from "@flanksource/clicky-ui";
import { useState, type ReactNode } from "react";
import type { DetectedFormat } from "./connectionFormats";

const STALE_DAYS = 7;

const ageDays = (format: DetectedFormat) =>
  Math.floor((Date.now() - Date.parse(format.newest.created)) / 86_400_000);

const age = (format: DetectedFormat) =>
  ageDays(format) <= 1 ? "New index today or yesterday" : `Last new index ${ageDays(format).toLocaleString()} days ago`;

export type DetectedFormatsListProps = {
  formats: readonly DetectedFormat[];
  /** Whether saving this format would change a connection that can be edited. */
  canSave: (format: DetectedFormat) => boolean;
  /** The index being saved, while a save runs. */
  saving: string | undefined;
  onUseNow: (format: DetectedFormat) => void;
  onSave: (format: DetectedFormat) => void;
  renderCreateProfile: (format: DetectedFormat) => ReactNode;
};

/**
 * The detected index families as an inline list: the recently written ones, with
 * the rest behind a toggle. This is the whole presentation of the offer, so a
 * different layout replaces this component alone.
 */
export function DetectedFormatsList({ formats, ...actions }: DetectedFormatsListProps) {
  const [showOld, setShowOld] = useState(false);
  const recent = formats.filter((format) => ageDays(format) <= STALE_DAYS);
  const older = recent.length ? formats.length - recent.length : 0;
  const shown = older && !showOld ? recent : formats;
  return (
    <div className="divide-y rounded-lg border bg-card">
      {shown.map((format) => (
        <div
          key={format.index}
          data-format-index={format.index}
          className="flex flex-wrap items-center justify-between gap-3 px-4 py-3"
        >
          <div className="min-w-0 space-y-0.5">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium">{format.title}</span>
              <Badge size="sm">{format.signal}</Badge>
              {format.current ? <Badge size="sm">in use</Badge> : null}
            </div>
            <div className="text-sm text-muted-foreground">
              <code>{format.index}</code> · {age(format)}
            </div>
            {format.problem ? <p className="text-sm text-destructive">Can't be read yet: {format.problem}</p> : null}
          </div>
          {format.problem ? null : <FormatActions format={format} {...actions} />}
        </div>
      ))}
      {older ? (
        <div className="px-4 py-2">
          <Button size="sm" variant="link" onClick={() => setShowOld(!showOld)}>
            {showOld ? "Hide older indexes" : `Show ${older} older`}
          </Button>
        </div>
      ) : null}
    </div>
  );
}

function FormatActions({
  format,
  canSave,
  saving,
  onUseNow,
  onSave,
  renderCreateProfile,
}: Omit<DetectedFormatsListProps, "formats"> & { format: DetectedFormat }) {
  if (format.signal === "logs") return renderCreateProfile(format);
  if (!format.properties) throw new Error(`trace format ${format.index} came without connection properties`);
  return (
    <div className="flex gap-2">
      <Button size="sm" variant="outline" onClick={() => onUseNow(format)}>
        Use now
      </Button>
      {canSave(format) ? (
        <Button size="sm" loading={saving === format.index} disabled={saving !== undefined} onClick={() => onSave(format)}>
          Save to connection
        </Button>
      ) : null}
    </div>
  );
}
