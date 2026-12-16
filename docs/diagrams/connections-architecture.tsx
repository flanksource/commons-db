// @live
// Connection architecture: where a connection record is found, how its
// references are resolved, the typed connection built from it and what that
// connection opens. For the Connections guide's overview page.
// Render with: pnpm run render:diagrams connections-architecture
import type { CSSProperties } from 'react';
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, NIGHT, Title } from './night';
import { Band, EdgeLabel, flow, Mono, TONE } from './kit';

const ROW: CSSProperties = { display: 'flex', justifyContent: 'space-between', gap: 40 };
const W = 246;

export default function ConnectionsArchitecture() {
  return (
    <div style={canvas(1200, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 64 }}>
            <Band label="Connection flow" color={TONE.connection}>
              <div style={ROW}>
                <Card id={id('record')} label="Record" color={TONE.connection} width={W}>
                  <Title size={17}>models.Connection</Title>
                  <Line>A name, a type, a url, credentials and a properties map. Every value may be a reference.</Line>
                  <Mono size={12} color={TONE.connection}>connection://acme/orders</Mono>
                </Card>
                <Card id={id('resolve')} label="Resolve" color={TONE.contract} width={W}>
                  <Title size={17}>HydrateConnection</Title>
                  <Line>Each reference becomes a literal value, then workload URLs and templates are expanded.</Line>
                  <Chips>
                    <Chip color={TONE.contract}>secret://</Chip>
                    <Chip color={TONE.contract}>configmap://</Chip>
                    <Chip color={TONE.contract}>helm://</Chip>
                    <Chip color={TONE.contract}>op://</Chip>
                  </Chips>
                </Card>
                <Card id={id('typed')} label="Typed" color={TONE.connection} width={W}>
                  <Title size={17}>connection.*</Title>
                  <Line>A struct per type reads the model into named fields and applies the caller's overrides.</Line>
                  <Chips>
                    <Chip>SQLConnection</Chip>
                    <Chip>AWSConnection</Chip>
                    <Chip>HTTPConnection</Chip>
                  </Chips>
                </Card>
                <Card id={id('use')} label="Use" color={TONE.query} width={W}>
                  <Title size={17}>Client</Title>
                  <Line>The typed connection opens the client a query kind, a filesystem or a probe needs.</Line>
                  <Chips>
                    <Chip color={TONE.query}>*sql.DB</Chip>
                    <Chip color={TONE.query}>Filesystem</Chip>
                    <Chip color={TONE.query}>ProbeModel</Chip>
                  </Chips>
                </Card>
              </div>
            </Band>

            <Band label="Where a record is found" color={TONE.store}>
              <div style={ROW}>
                <Card id={id('virtual')} label="Virtual" color={TONE.store} width={W}>
                  <Title size={17}>virtual.Registry</Title>
                  <Line>Connections the host answers from its own configuration, per request.</Line>
                </Card>
                <Card id={id('files')} label="Files" color={TONE.store} width={W}>
                  <Title size={17}>store.Store</Title>
                  <Line>Connection resources kept as YAML in global, app and working-directory layers.</Line>
                </Card>
                <Card id={id('table')} label="Table" color={TONE.store} width={W}>
                  <Title size={17}>connections table</Title>
                  <Line>Rows looked up by name and namespace, or by id.</Line>
                </Card>
                <Card id={id('catalog')} label="Catalog" color={TONE.store} width={W}>
                  <Title size={17}>catalog.Store</Title>
                  <Line>Organization-owned rows whose payload is encrypted under a key.</Line>
                </Card>
              </div>
            </Band>

            <Arrow from={id('record')} to={id('resolve')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.connection)} labels={{ middle: <EdgeLabel>hydrate</EdgeLabel> }} />
            <Arrow from={id('resolve')} to={id('typed')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.contract)} labels={{ middle: <EdgeLabel>literals</EdgeLabel> }} />
            <Arrow from={id('typed')} to={id('use')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.connection)} labels={{ middle: <EdgeLabel>Client()</EdgeLabel> }} />
            <Arrow from={id('files')} to={id('record')} startAnchor="top" endAnchor="bottom" {...flow(TONE.store)} labels={{ middle: <EdgeLabel>resolver</EdgeLabel> }} />
          </div>
        )}
      </Diagram>
      <div style={{ marginTop: 20, fontSize: 13, color: NIGHT.muted }}>A resolver attached to the context answers a reference first, and a reference it does not define falls through to the next resolver, then to the table.</div>
    </div>
  );
}
