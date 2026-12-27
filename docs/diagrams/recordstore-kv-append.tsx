// @live
// kv backend: the path of an append and of a scan through the stream lock, the
// schema resolver and the cache store. Meta is written last and is the commit
// point. For the kv backend page.
// Render with: pnpm run render:diagrams recordstore-kv-append
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { Code, EdgeLabel, flow, Note, StepLine } from './kit';
import { SHARED, STORE, WIDTH } from './recordstore-kit';

export default function KVAppend() {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 80 }}>
            <Card id={id('append')} label="Append, under the stream lock" color={STORE} width={600}>
              <StepLine n={1} color={STORE}><Code>openStream</Code>: GET <Code>meta</Code>, or start a new generation that expires at now + TTL</StepLine>
              <StepLine n={2} color={STORE}><Code>prune</Code>: delete entries past <Code>HighSeq</Code> that a crash left</StepLine>
              <StepLine n={3} color={STORE}><Code>trim</Code>: for RetainRows, move <Code>LowSeq</Code> past rows older than the TTL</StepLine>
              <StepLine n={4} color={STORE}><Code>unstored</Code>: for a keyed kind, MGET <Code>row/&lt;key&gt;</Code> and skip committed keys</StepLine>
              <StepLine n={5} color={STORE}><Code>write</Code>: chunks or rows, ahead of the meta</StepLine>
              <StepLine n={6} color={STORE}><Code>slide</Code>: for RetainRows, move the expiry to now + TTL</StepLine>
              <StepLine n={7} color={SHARED}><Code>writeMeta</Code>: SET <Code>meta</Code> with the stream TTL. This is the commit point.</StepLine>
              <Chips>
                <Chip>StreamLocks</Chip>
                <Chip>SchemaResolver</Chip>
                <Chip>ErrCapacity before any write</Chip>
              </Chips>
            </Card>

            <div style={{ display: 'flex', flexDirection: 'column', gap: 56, width: 424 }}>
              <Card id={id('scan')} label="Scan(afterSeq)" color={STORE} width={424}>
                <Title size={17}>Reads only LowSeq … HighSeq of meta</Title>
                <Line>A missing seq inside that range is an error, not a short stream. Anything an interrupted write left outside it is invisible.</Line>
              </Card>
              <Card id={id('store')} label="cache.Store" color={SHARED} width={424}>
                <Title size={17}>Strings and sorted sets</Title>
                <Note style={{ marginTop: 10 }}>GET, SET with a TTL, DEL, EXPIRE and MGET; ZADD, ZREM, ZRANGEBYSCORE and ZREMRANGEBYSCORE</Note>
                <Chips>
                  <Chip color={SHARED}>cache.NewMemory()</Chip>
                  <Chip color={SHARED}>valkey.NewStore(client)</Chip>
                </Chips>
              </Card>
            </div>

            <Arrow from={id('append')} to={id('store')} startAnchor="right" endAnchor="left" path="straight" {...flow(STORE)} />
            <Arrow from={id('scan')} to={id('store')} startAnchor="bottom" endAnchor="top" path="straight" {...flow(STORE)} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
