// @live
// Worked example: a deadlock sync. Reports read from a database's
// system_health event file are appended to a keyed, row-retained stream per
// environment. For the worked examples page.
// Render with: pnpm run render:diagrams recordstore-deadlocks
import { Capture } from './recordstore-capture';

export default function Deadlocks() {
  return (
    <Capture
      producer={{
        label: 'deadlocks.Sync',
        title: 'system_health event file',
        steps: [
          'Scan the newest stored rows for the latest timestamp',
          'Load deadlock reports from a little before it',
          'Decode each graph and analyse its shape',
          'AppendTyped, sorted by timestamp and id; stored ids are skipped',
        ],
      }}
      kind={{
        name: 'sql_deadlock',
        declared: [
          ['stream', 'sql-deadlocks.<env>'],
          ['KeyColumn', 'id'],
          ['Retention', 'RetainRows'],
          ['TimeColumn', 'timestamp'],
        ],
      }}
      sqlite={{
        path: '…/environments/<env>/records.sqlite',
        table: 'records_sql_deadlock',
        notes: ['A unique (stream_id, id) index makes the append skip a re-read graph.', 'Each append deletes rows older than the TTL.'],
      }}
      kv={{
        prefix: '<prefix>/sql-deadlocks.<env>/',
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
