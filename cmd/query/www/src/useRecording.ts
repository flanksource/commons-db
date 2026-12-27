import { useMutation, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";
import {
  covers,
  holdRecording,
  isRunning,
  joinable,
  keepRecording,
  listRecordings,
  readRecording,
  startRecording,
  stopRecording,
  type RecordedRows,
  type Recording,
  type RecordingTarget,
} from "./recordings";

const REFRESH_MS = 5_000;
/** The longest a capture runs, so one that started before the window but reaches into it is read too. */
const LONGEST_MINUTES = 60;

const recordedKey = (id: string, running: boolean) => ["recorded", id, running] as const;

/** One capture and the rows it stored. */
export type Recorded<Row> = { recording: Recording; rows: Row[] };

/**
 * The captures of a data source over the last `minutes`. Opening one records:
 * it joins a capture already running, or starts one that stops with the page.
 */
export function useRecording<Row extends { key: string }>(target: RecordingTarget, minutes: number) {
  const client = useQueryClient();
  const { kind, connectionId, namespace } = target;
  const listKey = useMemo(() => ["recordings", kind, connectionId, minutes] as const, [kind, connectionId, minutes]);
  const startKey = useMemo(() => ["recording-start", kind, connectionId, namespace ?? ""] as const, [kind, connectionId, namespace]);

  const list = useQuery({
    queryKey: listKey,
    queryFn: ({ signal }) => listRecordings(target, minutes + LONGEST_MINUTES, signal),
    refetchInterval: REFRESH_MS,
  });
  // A query rather than an effect, so two views opening at once start one.
  const started = useQuery({
    queryKey: startKey,
    queryFn: async () => {
      const running = (await listRecordings(target, LONGEST_MINUTES * 24)).find((item) => joinable(item) && covers(item, target));
      const recording = running ?? (await startRecording(target));
      void client.invalidateQueries({ queryKey: ["recordings", kind, connectionId] });
      return { id: recording.id, own: !running };
    },
    staleTime: Infinity,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });

  const [keep, setKeep] = useState(false);
  const own = started.data?.own ? started.data.id : undefined;
  useEffect(() => {
    if (!own) return;
    return holdRecording(own, () => client.removeQueries({ queryKey: startKey }));
  }, [own, client, startKey]);
  useEffect(() => {
    if (own) keepRecording(own, keep);
  }, [own, keep]);

  const recordings = list.data ?? [];
  const reads = useQueries({
    queries: recordings.map((item) => {
      const running = isRunning(item);
      const held = () =>
        client.getQueryData<RecordedRows<Row>>(recordedKey(item.id, running)) ?? client.getQueryData<RecordedRows<Row>>(recordedKey(item.id, true));
      return {
        queryKey: recordedKey(item.id, running),
        queryFn: ({ signal }: { signal: AbortSignal }) => readRecording<Row>(item.id, held(), signal, ({ row }) => row.key),
        placeholderData: held,
        staleTime: running ? 0 : Infinity,
        refetchInterval: running ? REFRESH_MS : (false as const),
      };
    }),
  });

  const stop = useMutation({
    mutationFn: stopRecording,
    onSettled: () => client.invalidateQueries({ queryKey: ["recordings", kind, connectionId] }),
  });
  const live = recordings.find((item) => isRunning(item) && covers(item, target));
  const report = live?.summary?.source?.report;
  return {
    recorded: recordings.map((recording, index): Recorded<Row> => ({ recording, rows: [...(reads[index]?.data?.rows.values() ?? [])] })),
    loading: list.isPending || reads.some((read) => read.isPending) || (started.isFetching && !live),
    live,
    starting: started.isFetching,
    error: started.error ?? list.error ?? reads.find((read) => read.error)?.error ?? stop.error ?? null,
    problem: report?.problem ?? (live ? undefined : recordings[0]?.error),
    unavailable: report?.unavailable ?? [],
    /** Whether this page started the capture, and so stops it. */
    own: own !== undefined && live?.id === own,
    keep,
    setKeep,
    record: () => void started.refetch(),
    stop: () => live && stop.mutate(live.id),
  };
}
