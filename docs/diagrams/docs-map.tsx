// @live
// The three guides: connections resolve credentials and clients, query kinds
// read rows through a connection, and recordstore keeps what they produce.
// For the home page. Render with: pnpm run render:diagrams
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { EdgeLabel, flow, TONE } from './kit';

const W = 330;

export default function DocsMap() {
  return (
    <div style={canvas(1200, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
              <Card id={id('connections')} label="connections" color={TONE.connection} width={W}>
                <Title size={17}>Where and how to connect</Title>
                <Line>A named connection holds a URL and credentials, resolved from secrets, and builds a client.</Line>
                <Chips>
                  <Chip color={TONE.connection}>sql</Chip>
                  <Chip color={TONE.connection}>http</Chip>
                  <Chip color={TONE.connection}>kubernetes</Chip>
                  <Chip color={TONE.connection}>aws</Chip>
                  <Chip color={TONE.connection}>s3</Chip>
                </Chips>
              </Card>

              <Card id={id('query')} label="query kinds" color={TONE.query} width={W}>
                <Title size={17}>What to read</Title>
                <Line>A query kind turns a spec, parameters and filters into pages of typed rows from one source.</Line>
                <Chips>
                  <Chip color={TONE.query}>sql</Chip>
                  <Chip color={TONE.query}>prometheus</Chip>
                  <Chip color={TONE.query}>opensearch</Chip>
                  <Chip color={TONE.query}>k8s logs</Chip>
                </Chips>
              </Card>

              <Card id={id('store')} label="recordstore" color={TONE.store} width={W}>
                <Title size={17}>Where rows are kept</Title>
                <Line>Record streams append, follow and serve rows from a backend chosen per kind.</Line>
                <Chips>
                  <Chip color={TONE.store}>sqlite</Chip>
                  <Chip color={TONE.store}>ndjson</Chip>
                  <Chip color={TONE.store}>kv</Chip>
                  <Chip color={TONE.store}>chunklog</Chip>
                </Chips>
              </Card>
            </div>

            <Arrow from={id('connections')} to={id('query')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.connection)} labels={{ middle: <EdgeLabel>client</EdgeLabel> }} />
            <Arrow from={id('query')} to={id('store')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.query)} labels={{ middle: <EdgeLabel>rows</EdgeLabel> }} />
          </>
        )}
      </Diagram>
    </div>
  );
}
