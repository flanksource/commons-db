// @live
// kv backend key layout under <prefix>/<stream>/: chunks for an unkeyed kind,
// one key per row for a keyed kind. Both commit through meta.
// For the kv backend page.
// Render with: pnpm run render:diagrams recordstore-kv-layout
import { Diagram } from '@flanksource/facet';
import { Card, canvas, Line } from './night';
import { Band, Field, Fields } from './kit';
import { SHARED, STORE, WIDTH, cols } from './recordstore-kit';

const W = 244;

export default function KVLayout() {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {() => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 56 }}>
            <Band label="Unkeyed kind: chunks" color={STORE}>
              <div style={cols(4, 20)}>
                <Card id="c-meta" label="meta · string" color={SHARED} width={W}>
                  <Line>The stream's Meta as JSON. The commit point: readers trust nothing outside its low and high seq.</Line>
                </Card>
                <Card id="c-index" label="index · zset" color={STORE} width={W}>
                  <Fields>
                    <Field name="member" note="first seq, 19 digits" />
                    <Field name="score" note="first seq" />
                  </Fields>
                  <Line size={13}>Scan order: chunks by the seq of their first row.</Line>
                </Card>
                <Card id="c-chunk" label="chunk/<first> · string" color={STORE} width={W}>
                  <Fields>
                    <Field name="value" note="[row, row, …]" />
                    <Field name="size" note="≤ MaxChunkBytes" />
                  </Fields>
                  <Line size={13}>One append's rows, split to the cap. Written once, never rewritten.</Line>
                </Card>
                <Card id="c-appended" label="appended · zset" color={STORE} width={W}>
                  <Fields>
                    <Field name="member" note="first seq, 19 digits" />
                    <Field name="score" note="append time, µs" />
                  </Fields>
                  <Line size={13}>Trim finds the chunks appended before an instant.</Line>
                </Card>
              </div>
            </Band>

            <Band label="Keyed kind: one key per row" color={STORE}>
              <div style={cols(4, 20)}>
                <Card id="r-meta" label="meta · string" color={SHARED} width={W}>
                  <Line>A row counts only under this generation, between low and high seq.</Line>
                </Card>
                <Card id="r-seqs" label="seqs · zset" color={STORE} width={W}>
                  <Fields>
                    <Field name="member" note="<seq>/<key>" />
                    <Field name="score" note="seq" />
                  </Fields>
                  <Line size={13}>Scan order. Trim drops members below the low seq.</Line>
                </Card>
                <Card id="r-row" label="row/<key> · string" color={STORE} width={W}>
                  <Fields>
                    <Field name="generation" />
                    <Field name="seq" />
                    <Field name="row" note="JSON" />
                  </Fields>
                  <Line size={13}>One read tells an append whether a key is stored. Rows age out on their own TTL.</Line>
                </Card>
                <Card id="r-appended" label="appended · zset" color={STORE} width={W}>
                  <Fields>
                    <Field name="member" note="<seq>/<key>" />
                    <Field name="score" note="append time, µs" />
                  </Fields>
                  <Line size={13}>Trim finds the rows appended before an instant.</Line>
                </Card>
              </div>
            </Band>
          </div>
        )}
      </Diagram>
    </div>
  );
}
