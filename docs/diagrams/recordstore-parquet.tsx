// @live
// Sealing an ndjson stream to a parquet file: how rows map to columns, what
// falls back to JSON text, and which registrations read the same file.
// For the parquet page.
// Render with: pnpm run render:diagrams recordstore-parquet
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { Code, EdgeLabel, flow, Note } from './kit';
import { CONTRACT, SHARED, STORE, WIDTH } from './recordstore-kit';

export default function Parquet() {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 56 }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 64 }}>
              <Card id={id('plain')} label="<stream>.ndjson" color={STORE} width={320}>
                <Title size={17}>A stream is sealed</Title>
                <Line>Seal holds the stream's rows in memory, bounded by MaxBytes, and rewrites them through the codec.</Line>
              </Card>
              <Card id={id('file')} label="<stream>.ndjson.parquet" color={SHARED} width={400}>
                <Title size={17}>One parquet file</Title>
                <Line>A non-null <Code>seq</Code> column first, then one column per top-level key, with zstd column chunks.</Line>
                <Chips>
                  <Chip color={SHARED}>string</Chip>
                  <Chip color={SHARED}>boolean</Chip>
                  <Chip color={SHARED}>int64</Chip>
                  <Chip color={SHARED}>double</Chip>
                </Chips>
              </Card>
              <Card id={id('rows')} label="Read back" color={STORE} width={320}>
                <Title size={17}>Rows as written</Title>
                <Line>Numbers return as json.Number. Reopening writes the file plain again.</Line>
              </Card>
            </div>

            <div style={{ display: 'flex', justifyContent: 'space-between', gap: 40 }}>
              <Card id={id('text')} label="Kept as JSON text" color={CONTRACT} width={536}>
                <Line>A nested value, a column mixing types, an explicit null in a sealed stream, or a number no int64 or double reproduces is stored as JSON text in a string column. The file's <Code>recordstore.json</Code> key-value metadata names those columns, and they are decoded on read.</Line>
              </Card>
              <Card id={id('modules')} label="Two modules, one layout" color={CONTRACT} width={536}>
                <Line>Import one of them. Both register <Code>parquet</Code> as an ndjson sealed format and a spool format, and read each other's files.</Line>
                <Chips>
                  <Chip color={CONTRACT}>recordstore/parquet · arrow-go</Chip>
                  <Chip color={CONTRACT}>recordstore/duckdb/parquet · cgo</Chip>
                </Chips>
              </Card>
            </div>
            <Note>Registering a format name or suffix twice panics, which is why only one module may be imported.</Note>

            <Arrow from={id('plain')} to={id('file')} startAnchor="right" endAnchor="left" path="straight" {...flow(STORE)} labels={{ middle: <EdgeLabel>Seal</EdgeLabel> }} />
            <Arrow from={id('file')} to={id('rows')} startAnchor="right" endAnchor="left" path="straight" {...flow(SHARED)} labels={{ middle: <EdgeLabel>Scan</EdgeLabel> }} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
