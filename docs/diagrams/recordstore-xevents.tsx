// @live
// Worked example: a sql_xevent trace span. Extended events polled from a ring
// buffer or event file are appended to an unkeyed stream per span, in
// records.sqlite or valkey. For the worked examples page.
// Render with: pnpm run render:diagrams recordstore-xevents
import { Capture } from './recordstore-capture';

export default function XEvents() {
  return (
    <Capture
      producer={{
        label: 'sql_xevent span',
        title: 'XE session, ring_buffer or event_file',
        steps: [
          'Start: an empty append creates the stream, named by the trace id',
          'Poll every second: Drain dedupes on the event sequence and queues one append per poll',
          'Checkpoint: wait for queued polls to commit, return the EventsRef window',
          'Stop: final drain, commit, seal the stream',
        ],
      }}
      kind={{
        name: 'sql_xevent',
        declared: [
          ['stream', 'trace id, 16 hex'],
          ['KeyColumn', 'none: unkeyed'],
          ['Retention', 'RetainStream'],
          ['TimeColumn', 'timestamp'],
        ],
      }}
      sqlite={{
        path: '…/environments/<env>/records.sqlite',
        table: 'records_sql_xevent',
        notes: ['One transaction per poll: rows, record_appends and record_streams together.', 'No unique index: every row is stored.'],
      }}
      kv={{
        prefix: '<prefix>/<trace id>/',
        keys: [
          ['meta', 'commit point'],
          ['index', 'chunks by first seq'],
          ['chunk/<first seq>', '[row × n]'],
          ['appended', 'chunk → append time'],
        ],
      }}
    />
  );
}
