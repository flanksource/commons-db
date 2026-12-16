// @live
// duckdb backend: three generic tables hold every kind, so a new kind needs
// no DDL. Rows are JSON text. For the duckdb backend page.
// Render with: pnpm run render:diagrams recordstore-duckdb-layout
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, canvas, Line } from './night';
import { EdgeLabel, Field, Fields, link } from './kit';
import { SHARED, STORE, WIDTH } from './recordstore-kit';

export default function DuckDBLayout() {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 56 }}>
            <Card id={id('streams')} label="record_streams" color={SHARED} width={336}>
              <Fields>
                <Field name="stream_id, kind, generation" />
                <Field name="total, low_seq, high_seq" />
                <Field name="updated_at, expires_at" note="ns since epoch" />
                <Field name="sealed, capped, compactions" />
              </Fields>
              <Line size={13}>One row per stream. Times are nanoseconds, because DuckDB timestamps stop at microseconds.</Line>
            </Card>
            <Card id={id('rows')} label="record_rows" color={STORE} width={336}>
              <Fields>
                <Field name="stream_id, seq" />
                <Field name="row_key" note="keyed kinds" />
                <Field name="row_json" note="the row as JSON text" />
              </Fields>
              <Line size={13}>Every kind shares this table. Queryable with DuckDB SQL through json functions.</Line>
            </Card>
            <Card id={id('appends')} label="record_appends" color={STORE} width={336}>
              <Fields>
                <Field name="stream_id, last_seq" />
                <Field name="appended_at" note="ns since epoch" />
              </Fields>
              <Line size={13}>Append times, for Trim.</Line>
            </Card>

            <Arrow from={id('rows')} to={id('streams')} startAnchor="left" endAnchor="right" path="straight" {...link(STORE)} />
            <Arrow from={id('appends')} to={id('rows')} startAnchor="left" endAnchor="right" path="straight" {...link(STORE)} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
