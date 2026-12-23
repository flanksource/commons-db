// @live
// The kv backend over its two cache.Store implementations: process-local
// memory, and a valkey or redis server several processes share.
// For the memory and valkey backend pages.
// Render with: pnpm run render:diagrams recordstore-kv-stores
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { Band, EdgeLabel, flow } from './kit';
import { SHARED, STORE, WIDTH } from './recordstore-kit';

export default function KVStores() {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 64 }}>
            <Band label="cache.NewMemory(): one process" color={STORE}>
              <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 80 }}>
                <Card id={id('m-proc')} label="Process" color={STORE} width={440}>
                  <Title size={17}>kv.Backend</Title>
                  <Line>Tests, CLIs and single-process servers. Needs no server.</Line>
                </Card>
                <Card id={id('m-store')} label="In-process maps" color={SHARED} width={440}>
                  <Title size={17}>Strings and sorted sets</Title>
                  <Line>Behind one mutex, expired lazily on access. Lost when the process exits.</Line>
                </Card>
              </div>
            </Band>

            <Band label="valkey.NewStore(client): shared" color={SHARED}>
              <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 80 }}>
                <div style={{ display: 'flex', flexDirection: 'column', gap: 28 }}>
                  <Card id={id('v-a')} label="Process A" color={STORE} width={440}>
                    <Title size={17}>kv.Backend</Title>
                    <Line size={13}>Serialises its own appends per stream</Line>
                  </Card>
                  <Card id={id('v-b')} label="Process B" color={STORE} width={440}>
                    <Title size={17}>kv.Backend</Title>
                    <Line size={13}>Reads, or writes streams A does not</Line>
                  </Card>
                </div>
                <Card id={id('v-store')} label="valkey / redis" color={SHARED} width={440}>
                  <Title size={17}>Keys under the prefix</Title>
                  <Line>Every key carries the stream's expiry, so a stream leaves the server in one piece. Survives a process restart.</Line>
                  <Chips>
                    <Chip color={SHARED}>Prefix</Chip>
                    <Chip color={SHARED}>TTL</Chip>
                    <Chip color={SHARED}>MaxChunkBytes</Chip>
                  </Chips>
                </Card>
              </div>
            </Band>

            <Arrow from={id('m-proc')} to={id('m-store')} startAnchor="right" endAnchor="left" path="straight" {...flow(STORE)} labels={{ middle: <EdgeLabel>direct calls</EdgeLabel> }} />
            <Arrow from={id('v-a')} to={id('v-store')} startAnchor="right" endAnchor="left" {...flow(STORE)} />
            <Arrow from={id('v-b')} to={id('v-store')} startAnchor="right" endAnchor="left" {...flow(STORE)} labels={{ middle: <EdgeLabel>network</EdgeLabel> }} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
