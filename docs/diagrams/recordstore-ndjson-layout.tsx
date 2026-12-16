// @live
// ndjson backend file layout for one stream: the sidecar that commits it, the
// data file it names, and the trimmed file a Trim writes.
// For the ndjson backend page.
// Render with: pnpm run render:diagrams recordstore-ndjson-layout
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, canvas, Line } from './night';
import { EdgeLabel, Field, Fields, link } from './kit';
import { SHARED, STORE, WIDTH } from './recordstore-kit';

export default function NDJSONLayout() {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 80 }}>
            <Card id={id('sidecar')} label="<stream>.meta.json" color={SHARED} width={420}>
              <Fields>
                <Field name="stream, kind, generation" />
                <Field name="total, lowSeq, highSeq" />
                <Field name="updatedAt, expiresAt" />
                <Field name="capped, sealed" />
                <Field name="file" note="the data file it names" />
                <Field name="bytes" note="committed length" />
                <Field name="appends" note="[{last, at}]" />
                <Field name="keys" note="{key: seq}" />
              </Fields>
              <Line size={13}>Written to a temp file and renamed over. Anything in the data file past bytes is a torn append and is cut before the next write.</Line>
            </Card>

            <div style={{ display: 'flex', flexDirection: 'column', gap: 56, width: 420 }}>
              <Card id={id('data')} label="<stream>.ndjson" color={STORE} width={420}>
                <Fields>
                  <Field name={'{"seq":N,"row":{…}}'} note="one line per row" />
                </Fields>
                <Line size={13}>Append-only, up to MaxBytes. The seq opens each line, so a scan bisects on it. No offsets are stored.</Line>
              </Card>
              <Card id={id('trimmed')} label="<stream>@<low>.ndjson" color={STORE} width={420}>
                <Fields>
                  <Field name="lines" note="seq low … highSeq" />
                </Fields>
                <Line size={13}>Written by Trim before the sidecar names it. The old file is removed after the commit. @ is outside the stream id alphabet.</Line>
              </Card>
            </div>

            <Arrow from={id('sidecar')} to={id('data')} startAnchor="right" endAnchor="left" {...link(SHARED)} labels={{ middle: <EdgeLabel>file</EdgeLabel> }} />
            <Arrow from={id('sidecar')} to={id('trimmed')} startAnchor="right" endAnchor="left" {...link(SHARED)} labels={{ middle: <EdgeLabel>file, after Trim</EdgeLabel> }} />
            <Arrow from={id('data')} to={id('trimmed')} startAnchor="bottom" endAnchor="top" path="straight" {...link(STORE)} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
