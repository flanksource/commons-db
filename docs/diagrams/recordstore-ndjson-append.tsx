// @live
// ndjson backend: an append and a scan through the per-stream lock, and the
// per-kind directory they write. The sidecar rename is the commit point.
// For the ndjson backend page.
// Render with: pnpm run render:diagrams recordstore-ndjson-append
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { Code, EdgeLabel, flow, StepLine } from './kit';
import { SHARED, STORE, WIDTH } from './recordstore-kit';

export default function NDJSONAppend() {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 72 }}>
            <Card id={id('append')} label="Append, under the stream lock" color={STORE} width={620}>
              <StepLine n={1} color={STORE}><Code>find</Code>: read <Code>&lt;stream&gt;.meta.json</Code>; an expired stream has its files removed</StepLine>
              <StepLine n={2} color={STORE}><Code>openStream</Code>: a new stream rotates the kind directory, then writes its sidecar</StepLine>
              <StepLine n={3} color={STORE}><Code>trimLocked</Code>: RetainRows copies the kept lines to <Code>&lt;stream&gt;@&lt;low&gt;.ndjson</Code></StepLine>
              <StepLine n={4} color={STORE}><Code>unstored</Code>: a keyed kind skips keys the sidecar already lists</StepLine>
              <StepLine n={5} color={STORE}>Cap check: bytes + batch &gt; <Code>MaxBytes</Code> marks the stream capped and returns <Code>ErrCapacity</Code></StepLine>
              <StepLine n={6} color={STORE}><Code>appendData</Code>: truncate to the committed bytes, then write the lines</StepLine>
              <StepLine n={7} color={SHARED}><Code>writeSidecar</Code>: write a temp file and rename it over the sidecar. This is the commit point.</StepLine>
              <Chips>
                <Chip>StreamLocks</Chip>
                <Chip>opening mutex</Chip>
              </Chips>
            </Card>

            <div style={{ display: 'flex', flexDirection: 'column', gap: 56, width: 412 }}>
              <Card id={id('scan')} label="Scan(afterSeq)" color={STORE} width={412}>
                <Title size={17}>Bisects the file by byte offset</Title>
                <Line>Finds the first line after the seq in O(log size) reads, then reads to the sidecar's byte count and checks every seq.</Line>
              </Card>
              <Card id={id('dir')} label="<dir>/<kind>/" color={SHARED} width={412}>
                <Title size={17}>Per stream</Title>
                <Line>A data file and a sidecar. A new stream removes expired streams of its kind, then the least recently written beyond KeepStreams. A stream being written is skipped.</Line>
              </Card>
            </div>

            <Arrow from={id('append')} to={id('dir')} startAnchor="right" endAnchor="left" path="straight" {...flow(STORE)} />
            <Arrow from={id('scan')} to={id('dir')} startAnchor="bottom" endAnchor="top" path="straight" {...flow(STORE)} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
