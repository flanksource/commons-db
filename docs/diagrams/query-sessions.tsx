// @live
// A streaming session: a provider's emitted rows go through the trace pipeline
// into the session's ring buffer, which feeds live subscribers and, for a
// capture, the registry's store and event sink. For the streaming page.
// Render with: pnpm run render:diagrams query-sessions
import type { CSSProperties } from 'react';
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { Band, Code, EdgeLabel, flow, TONE } from './kit';

const ROW: CSSProperties = { display: 'flex', justifyContent: 'space-between', alignItems: 'stretch' };

export default function QuerySessions() {
  return (
    <div style={canvas(1200, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 64 }}>
            <Band label="trace: one row at a time" color={TONE.query}>
              <div style={ROW}>
                <Card id={id('stream')} label="StreamProvider" color={TONE.query} width={240}>
                  <Title size={17}>Stream(emit)</Title>
                  <Line size={13}>Blocks and calls emit for each row until the context ends.</Line>
                  <Chips>
                    <Chip>k8s</Chip>
                    <Chip>loki</Chip>
                    <Chip>opensearch</Chip>
                  </Chips>
                </Card>
                <Card id={id('pipeline')} label="Pipeline" color={TONE.contract} width={240}>
                  <Title size={17}>buffer and transform</Title>
                  <Line size={13}>
                    Optional <Code>trace.buffer</Code> batches rows for processors, then aliases, filters and columns.
                  </Line>
                </Card>
                <Card id={id('session')} label="Session" color={TONE.query} width={240}>
                  <Title size={17}>ring buffer</Title>
                  <Line size={13}>
                    Keeps the last <Code>maxEvents</Code> events and runs for at most <Code>maxDuration</Code>.
                  </Line>
                </Card>
                <Card id={id('subscribers')} label="Subscribers" color={TONE.store} width={240}>
                  <Title size={17}>replay, then live</Title>
                  <Line size={13}>Subscribe or SubscribeFrom a sequence. A slow subscriber drops events, never the ring.</Line>
                </Card>
              </div>
            </Band>

            <Band label="registry" color={TONE.store}>
              <div style={ROW}>
                <Card id={id('top')} label="Top" color={TONE.query} width={320}>
                  <Title size={17}>sampled snapshots</Title>
                  <Line size={13}>Re-runs the query every interval. Each snapshot replaces the last as one event.</Line>
                </Card>
                <Card id={id('view')} label="View role" color={TONE.store} width={320}>
                  <Title size={17}>in memory</Title>
                  <Line size={13}>Never persisted. Reaped after ViewGrace with no subscriber. Counts against MaxViews.</Line>
                </Card>
                <Card id={id('capture')} label="Capture role" color={TONE.store} width={320}>
                  <Title size={17}>persisted</Title>
                  <Line size={13}>Begins a record in the SessionStore, heartbeats it, appends every event to the EventSink. Counts against MaxSessions.</Line>
                </Card>
              </div>
            </Band>

            <Arrow from={id('stream')} to={id('pipeline')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.query)} />
            <Arrow from={id('pipeline')} to={id('session')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.contract)} />
            <Arrow from={id('session')} to={id('subscribers')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.store)} />
            <Arrow from={id('session')} to={id('capture')} startAnchor="bottom" endAnchor="top" {...flow(TONE.store)} labels={{ middle: <EdgeLabel>capture</EdgeLabel> }} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
