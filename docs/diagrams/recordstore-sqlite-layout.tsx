// @live
// The tables of a sqlite record file: the catalog beside one records_<kind>
// table per kind. For the sqlite backend page.
// Render with: pnpm run render:diagrams recordstore-sqlite-layout
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, canvas, Line } from './night';
import { EdgeLabel, Field, Fields, link } from './kit';
import { CONTRACT, READ, SHARED, STORE, WIDTH } from './recordstore-kit';

export default function SQLiteLayout() {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 72 }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', gap: 40 }}>
              <Card id={id('format')} label="record_store_format" color={CONTRACT} width={330}>
                <Fields>
                  <Field name="key" note="always 1" />
                  <Field name="version" note="catalog version, 6" />
                </Fields>
                <Line size={13}>A mismatch rebuilds a derived file and refuses a durable one.</Line>
              </Card>
              <Card id={id('kinds')} label="record_kinds" color={SHARED} width={330}>
                <Fields>
                  <Field name="kind" note="primary key" />
                  <Field name="table_name" />
                  <Field name="columns" note="storage signature" />
                  <Field name="indexes" note="JSON" />
                </Fields>
              </Card>
              <Card id={id('ledger')} label="record_spool_batches" color={READ} width={330}>
                <Fields>
                  <Field name="batch_id" note="primary key" />
                  <Field name="producer, producer_seq" />
                  <Field name="outcome, results" />
                  <Field name="ingested_at" />
                </Fields>
                <Line size={13}>A batch id already here is answered, not applied twice.</Line>
              </Card>
            </div>

            <div style={{ display: 'flex', justifyContent: 'space-between', gap: 40 }}>
              <Card id={id('records')} label="records_<kind>" color={STORE} width={330}>
                <Fields>
                  <Field name="stream_id, seq" note="primary key" />
                  <Field name="<kind columns>" note="safe names" />
                  <Field name="(stream_id, key)" note="unique, keyed kinds" />
                </Fields>
                <Line size={13}>Selected through aliases back to the declared names.</Line>
              </Card>
              <Card id={id('streams')} label="record_streams" color={STORE} width={330}>
                <Fields>
                  <Field name="stream_id" note="primary key" />
                  <Field name="generation, kind" />
                  <Field name="total, low_seq, high_seq" />
                  <Field name="updated_at, expires_at" note="expires_at indexed" />
                  <Field name="capped, sealed, compactions" />
                </Fields>
              </Card>
              <Card id={id('appends')} label="record_appends" color={STORE} width={330}>
                <Fields>
                  <Field name="stream_id, last_seq" note="primary key" />
                  <Field name="appended_at" />
                </Fields>
                <Line size={13}>One row per append. Trim finds the last seq appended before an instant.</Line>
              </Card>
            </div>

            <Arrow from={id('records')} to={id('streams')} startAnchor="right" endAnchor="left" path="straight" {...link(STORE)} labels={{ middle: <EdgeLabel>N:1</EdgeLabel> }} />
            <Arrow from={id('appends')} to={id('streams')} startAnchor="left" endAnchor="right" path="straight" {...link(STORE)} labels={{ middle: <EdgeLabel>N:1</EdgeLabel> }} />
            <Arrow from={id('kinds')} to={id('records')} startAnchor="bottom" endAnchor="top" {...link(SHARED)} labels={{ middle: <EdgeLabel>table_name</EdgeLabel> }} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
