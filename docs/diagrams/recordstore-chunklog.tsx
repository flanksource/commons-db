// @live
// Replicated chunk log: writers ship ndjson chunks to a shared store, one
// leased compactor gives rows global seqs and ages them through tiers, and
// readers tail or run SQL. For the chunklog page.
// Render with: pnpm run render:diagrams recordstore-chunklog
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { EdgeLabel, flow, link } from './kit';
import { CONTRACT, EXTERNAL, READ, SHARED, STORE, WIDTH } from './recordstore-kit';

const SIDE = 290;
const MID = 380;

export default function Chunklog() {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 72 }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
              <div style={{ display: 'flex', flexDirection: 'column', gap: 28 }}>
                <Card id={id('w1')} label="Node A" color={EXTERNAL} width={SIDE}>
                  <Title size={16}>Writer over a local store</Title>
                  <Line size={13}>Appends locally, returns once the rows are shipped</Line>
                </Card>
                <Card id={id('w2')} label="Node B" color={EXTERNAL} width={SIDE}>
                  <Title size={16}>Writer over a local store</Title>
                  <Line size={13}>Has its own node identity and seqs</Line>
                </Card>
              </div>

              <Card id={id('store')} label="chunklog.Store" color={SHARED} width={MID}>
                <Title size={17}>Immutable objects</Title>
                <Chips>
                  <Chip color={SHARED}>t0 · plain ndjson</Chip>
                  <Chip color={SHARED}>t1 · zstd, gseqs</Chip>
                  <Chip color={SHARED}>t2… · merged</Chip>
                  <Chip color={SHARED}>head · the commit</Chip>
                  <Chip color={SHARED}>_sqlite</Chip>
                </Chips>
                <Line size={13}>DirStore, S3 or GCS. Each commit creates the next head.</Line>
              </Card>

              <Card id={id('compactor')} label="Compactor" color={CONTRACT} width={SIDE}>
                <Title size={17}>One holds the lease</Title>
                <Line size={13}>Assigns gseqs, merges tiers, drops rows and fields, expires old ranges</Line>
              </Card>
            </div>

            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
              <Card id={id('reader')} label="Reader" color={READ} width={SIDE}>
                <Title size={17}>Tail with a Cursor</Title>
                <Line size={13}>Compacted rows after Gseq, then uncompacted rows, each exactly once</Line>
              </Card>
              <Card id={id('engine')} label="engine + live" color={READ} width={MID}>
                <Title size={17}>engine.SQL</Title>
                <Line size={13}>Attaches the sqlite partitions and the live store read-only, with one view per kind</Line>
              </Card>
              <Card id={id('tier')} label="sqlitetier" color={STORE} width={SIDE}>
                <Title size={17}>Partition files</Title>
                <Line size={13}>A compactor hook folds compacted rows into typed sqlite partitions</Line>
              </Card>
            </div>

            <Arrow from={id('w1')} to={id('store')} startAnchor="right" endAnchor="left" path="straight" {...flow(EXTERNAL)} />
            <Arrow from={id('w2')} to={id('store')} startAnchor="right" endAnchor="left" path="straight" {...flow(EXTERNAL)} labels={{ middle: <EdgeLabel>t0</EdgeLabel> }} />
            <Arrow from={id('compactor')} to={id('store')} startAnchor="left" endAnchor="right" path="straight" {...flow(CONTRACT)} />
            <Arrow from={id('store')} to={id('reader')} startAnchor="bottom" endAnchor="top" path="straight" {...link(READ)} />
            <Arrow from={id('store')} to={id('engine')} startAnchor="bottom" endAnchor="top" path="straight" {...link(READ)} />
            <Arrow from={id('compactor')} to={id('tier')} startAnchor="bottom" endAnchor="top" path="straight" {...link(STORE)} labels={{ middle: <EdgeLabel>hook</EdgeLabel> }} />
            <Arrow from={id('tier')} to={id('engine')} startAnchor="left" endAnchor="right" path="straight" {...link(STORE)} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
