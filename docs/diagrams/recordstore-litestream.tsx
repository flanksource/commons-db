// @live
// Litestream replication of a sqlite record file to S3: restore on open,
// WAL shipping while the owner writes, and the object layout per catalog
// version. For the litestream S3 page.
// Render with: pnpm run render:diagrams recordstore-litestream
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { Code, EdgeLabel, flow, link } from './kit';
import { CONTRACT, EXTERNAL, SHARED, STORE, WIDTH } from './recordstore-kit';
import { Tree } from './recordstore-kit';

export default function Litestream() {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 56 }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 56 }}>
              <Card id={id('backend')} label="sqlite.Backend" color={STORE} width={320}>
                <Title size={17}>Options.Replica</Title>
                <Line>The writing process replicates its versioned file. A derived index cannot be replicated.</Line>
              </Card>
              <Card id={id('litestream')} label="Litestream" color={CONTRACT} width={320}>
                <Title size={17}>Replica.Client(name)</Title>
                <Line>Ships the WAL's frames, uploads a snapshot every SnapshotInterval and keeps them for SnapshotRetention.</Line>
              </Card>
              <Card id={id('s3')} label="S3 bucket" color={EXTERNAL} width={320}>
                <Title size={17}>conn.ObjectPath/v6/records.sqlite</Title>
                <Line>Each catalog version keeps its own copy.</Line>
              </Card>
            </div>

            <div style={{ display: 'flex', justifyContent: 'space-between', gap: 40 }}>
              <Card id={id('restore')} label="On a writable open" color={SHARED} width={536}>
                <Line>If the versioned file is missing, it is restored from the replica before the backend opens. An empty replica leaves the file absent, and the backend creates it.</Line>
                <Chips>
                  <Chip color={SHARED}>restored file wins over an older build's file</Chip>
                </Chips>
              </Card>
              <Card id={id('client')} label="litestreams3.Client" color={SHARED} width={536}>
                <Line>Builds the client from a commons-db S3 connection and its own keys, not the process's AWS environment.</Line>
                <Tree rows={[
                  ['assumeRole', 'refused'],
                  ['sessionToken', 'refused'],
                  ['bucket', 'required'],
                ]} />
              </Card>
            </div>

            <Arrow from={id('backend')} to={id('litestream')} startAnchor="right" endAnchor="left" path="straight" {...flow(STORE)} labels={{ middle: <EdgeLabel>WAL</EdgeLabel> }} />
            <Arrow from={id('litestream')} to={id('s3')} startAnchor="right" endAnchor="left" path="straight" {...flow(CONTRACT)} labels={{ middle: <EdgeLabel>put</EdgeLabel> }} />
            <Arrow from={id('client')} to={id('litestream')} startAnchor="top" endAnchor="bottom" {...link(SHARED)} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
