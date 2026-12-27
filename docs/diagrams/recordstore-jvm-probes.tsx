// @live
// Worked example: JVM probe watches and traces. A probe follower drains a
// diagnostics agent's ring into a keyed stream per probe generation.
// For the worked examples page.
// Render with: pnpm run render:diagrams recordstore-jvm-probes
import { Capture } from './recordstore-capture';

export default function JVMProbes() {
  return (
    <Capture
      producer={{
        label: 'ProbeFollower',
        title: 'Diagnostics agent ring',
        steps: [
          'Follow: a server replays the ring from its oldest seq; a span starts a fresh probe',
          'Read the probes since the cursor, with the generation pinned',
          'Append one final row per call when it returns or throws',
          'Close: a span stores calls still open with status open',
        ],
      }}
      kind={{
        name: 'jvm_trace',
        declared: [
          ['stream', 'one per probe generation'],
          ['KeyColumn', 'id'],
          ['Retention', 'RetainStream'],
          ['TimeColumn', 'none: seq order'],
        ],
      }}
      sqlite={{
        path: '…/environments/<env>/records.sqlite',
        table: 'records_jvm_trace',
        notes: ['A unique (stream_id, id) index skips a replayed call.', 'The whole stream expires after the TTL.'],
      }}
      kv={{
        prefix: '<prefix>/<probe stream>/',
        keys: [
          ['meta', 'commit point'],
          ['seqs', '<seq>/<id> → seq'],
          ['appended', 'same members → time'],
          ['row/<id>', 'generation, seq, row'],
        ],
      }}
    />
  );
}
