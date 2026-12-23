// @live
// sqlite backend: an append, an index import and a scan through one write
// transaction on the single writer connection, and the profile that reads the
// same file. For the sqlite backend page.
// Render with: pnpm run render:diagrams recordstore-sqlite-append
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { Code, EdgeLabel, flow, link, StepLine } from './kit';
import { READ, SHARED, STORE, WIDTH } from './recordstore-kit';

export default function SQLiteAppend() {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 56 }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'stretch', gap: 56 }}>
              <div style={{ display: 'flex', flexDirection: 'column', gap: 36, width: 250 }}>
                <Card id={id('append')} label="Notifier.Append" color={STORE} width={250} labelSize={11}>
                  <Title size={16}>Durable store</Title>
                  <Line size={13}>records.sqlite, its own index</Line>
                </Card>
                <Card id={id('import')} label="Indexer.Import" color={READ} width={250} labelSize={11}>
                  <Title size={16}>Derived index</Title>
                  <Line size={13}>index.sqlite. The first row must be HighSeq + 1.</Line>
                </Card>
              </div>

              <Card id={id('backend')} label="sqlite.Backend" color={STORE} width={540}>
                <StepLine n={1} color={STORE}><Code>purgeExpired</Code>: drop an expired incarnation of the stream</StepLine>
                <StepLine n={2} color={STORE}><Code>kindTable</Code>: reconcile <Code>records_&lt;kind&gt;</Code> against its storage signature</StepLine>
                <StepLine n={3} color={STORE}><Code>planAppend</Code>: typed rows, keys, retention</StepLine>
                <Chips>
                  <Chip>one write transaction</Chip>
                </Chips>
                <StepLine n={4} color={STORE}>Open the <Code>record_streams</Code> row, or a new generation</StepLine>
                <StepLine n={5} color={STORE}>RetainRows: delete rows older than the TTL</StepLine>
                <StepLine n={6} color={STORE}>Keyed: skip rows whose key already exists</StepLine>
                <StepLine n={7} color={STORE}>Insert at HighSeq + 1 and record the append</StepLine>
                <StepLine n={8} color={SHARED}>Update <Code>record_streams</Code> and COMMIT: rows and meta together</StepLine>
              </Card>

              <Card id={id('db')} label="sqlitedb.DB" color={SHARED} width={250} labelSize={11}>
                <Title size={16}>The file</Title>
                <Line size={13}>One writer connection in WAL mode and a query-only read pool. Write(fn) serialises mutations.</Line>
                <Chips>
                  <Chip color={SHARED}>Sweeper</Chip>
                  <Chip color={SHARED}>Lease</Chip>
                </Chips>
              </Card>
            </div>

            <div style={{ display: 'flex', paddingLeft: 306, gap: 56 }}>
              <Card id={id('scan')} label="Backend.Scan" color={STORE} width={540}>
                <Line>Pages <Code>WHERE stream_id = ? AND seq &gt; ? ORDER BY seq</Code> inside one read-only snapshot, so a reader never sees rows without their stream row.</Line>
              </Card>
              <Card id={id('profile')} label="sql profile" color={READ} width={250} labelSize={11}>
                <Line size={13}>Reads the same file through <Code>ReadDSN()</Code>, over typed columns.</Line>
              </Card>
            </div>

            <Arrow from={id('append')} to={id('backend')} startAnchor="right" endAnchor={{ position: 'left', offset: { y: -60 } }} {...flow(STORE)} />
            <Arrow from={id('import')} to={id('backend')} startAnchor="right" endAnchor={{ position: 'left', offset: { y: 60 } }} {...flow(READ)} />
            <Arrow from={id('backend')} to={id('db')} startAnchor="right" endAnchor="left" path="straight" {...flow(STORE)} labels={{ middle: <EdgeLabel>Write(tx)</EdgeLabel> }} />
            <Arrow from={id('backend')} to={id('scan')} startAnchor="bottom" endAnchor="top" path="straight" {...link(STORE)} />
            <Arrow from={id('db')} to={id('profile')} startAnchor="bottom" endAnchor="top" path="straight" {...link(READ)} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
