import { Button, useRouter, type OperationsApiClient } from "@flanksource/clicky-ui";
import { Callout } from "@flanksource/clicky-ui/data";
import type { ReactNode } from "react";
import { BuildProfileButton } from "./buildProfileAction";
import {
  useDetectedFormats,
  useFormatsConnection,
  useSaveFormat,
  type DetectedFormat,
  type FormatsConnection,
} from "./connectionFormats";
import { DetectedFormatsList } from "./detectedFormatsList";
import { connectionReference } from "./profileConnectionFilter";

const DEFAULT_TRACE_INDEX = "otel-traces-*";

/**
 * The connection page's list of the log and trace formats the cluster holds. It
 * only offers: nothing is switched or saved until the reader asks.
 */
export function DetectedFormats({ id, client }: { id: string; client: OperationsApiClient }) {
  const { navigate, pathname } = useRouter();
  const formats = useDetectedFormats(id);
  const connection = useFormatsConnection(id);
  const save = useSaveFormat(id);

  const useNow = (format: DetectedFormat) => {
    const params = new URLSearchParams(window.location.search);
    for (const key of ["trace", "span", "offset"]) params.delete(key);
    params.set("tab", "traces");
    for (const [key, value] of Object.entries(format.properties ?? {})) params.set(key, value);
    navigate(`${pathname}?${params}`);
  };
  const createProfile = (format: DetectedFormat) => {
    if (!format.profile || !connection.data) return null;
    return (
      <BuildProfileButton
        client={client}
        label="Create logs profile"
        variant="outline"
        draft={{
          ...format.profile,
          provider: { ...format.profile.provider, connection: connectionReference(connection.data) },
        }}
      />
    );
  };

  return (
    <section aria-label="Detected formats" className="space-y-2">
      <h2 className="text-sm font-semibold">Detected formats</h2>
      {formats.isPending ? (
        <p role="status" className="text-sm text-muted-foreground">
          Detecting log and trace formats… This can take up to 30 seconds.
        </p>
      ) : null}
      {formats.error ? <DetectionError error={formats.error} onRetry={() => void formats.refetch()} /> : null}
      <ConnectionError error={connection.error} />
      {formats.data?.formats.length === 0 ? (
        <p className="text-sm text-muted-foreground">No known log or trace format was found on this cluster.</p>
      ) : null}
      {formats.data?.formats.length ? (
        <DetectedFormatsList
          formats={formats.data.formats}
          canSave={canSave(connection.data)}
          saving={save.isPending ? save.variables.index : undefined}
          onUseNow={useNow}
          onSave={(format) => save.mutate(format)}
          renderCreateProfile={createProfile}
        />
      ) : null}
      {save.isSuccess ? (
        <p role="status" className="text-sm text-muted-foreground">
          Saved {save.variables.index} as the connection's index.
        </p>
      ) : null}
      <SaveError error={save.error} />
      <Incomplete reason={formats.data?.truncateReason} />
    </section>
  );
}

/**
 * What the Traces tab shows when the index it searched does not exist: the span
 * formats the cluster does have, to use for this visit or save to the connection.
 */
export function TraceFormatsOffer({
  id,
  index,
  onUseNow,
  onSaved,
}: {
  id: string;
  /** The index the address names; unset when the connection's own was searched. */
  index: string | undefined;
  onUseNow: (format: DetectedFormat) => void;
  onSaved: () => void;
}) {
  const formats = useDetectedFormats(id);
  const connection = useFormatsConnection(id);
  const save = useSaveFormat(id, onSaved);

  if (connection.isPending) return <p role="status">Reading the connection…</p>;
  const searched = index || connection.data?.properties?.index || DEFAULT_TRACE_INDEX;
  const missing = (
    <>
      No traces at <code>{searched}</code>.
    </>
  );
  const traces = formats.data?.formats.filter((format) => format.signal === "traces");

  return (
    <div className="space-y-2">
      <p className="text-sm">
        {missing}
        {traces?.length ? " This cluster has:" : null}
        {traces?.length === 0 ? " No known span format was found on this cluster." : null}
      </p>
      {formats.isPending ? (
        <p role="status" className="text-sm text-muted-foreground">
          Looking for trace indexes on this cluster… This can take up to 30 seconds.
        </p>
      ) : null}
      {formats.error ? <DetectionError error={formats.error} onRetry={() => void formats.refetch()} /> : null}
      <ConnectionError error={connection.error} />
      {traces?.length ? (
        <DetectedFormatsList
          formats={traces}
          canSave={canSave(connection.data)}
          saving={save.isPending ? save.variables.index : undefined}
          onUseNow={onUseNow}
          onSave={(format) => save.mutate(format)}
          renderCreateProfile={() => null}
        />
      ) : null}
      <SaveError error={save.error} />
      <Incomplete reason={formats.data?.truncateReason} />
    </div>
  );
}

// Not offered until the connection is known to be editable, nor when it would
// write what the connection already says.
const canSave = (connection: FormatsConnection | undefined) => (format: DetectedFormat) =>
  connection !== undefined &&
  !connection.read_only &&
  !connection.virtual &&
  (connection.properties?.index !== format.properties?.index ||
    connection.properties?.format !== format.properties?.format);

function DetectionError({ error, onRetry }: { error: Error; onRetry: () => void }) {
  return (
    <div role="alert" className="text-sm text-destructive">
      Could not detect index formats: {error.message}{" "}
      <Button size="sm" variant="outline" onClick={onRetry}>
        Retry
      </Button>
    </div>
  );
}

function ConnectionError({ error }: { error: Error | null }): ReactNode {
  if (!error) return null;
  return (
    <p role="alert" className="text-sm text-destructive">
      Saving and profile setup are unavailable: {error.message}
    </p>
  );
}

function SaveError({ error }: { error: Error | null }): ReactNode {
  if (!error) return null;
  return (
    <p role="alert" className="text-sm text-destructive">
      Could not save to the connection: {error.message}
    </p>
  );
}

function Incomplete({ reason }: { reason: string | undefined }): ReactNode {
  if (!reason) return null;
  return (
    <Callout variant="warning" label="Incomplete">
      <p>{reason}</p>
    </Callout>
  );
}
