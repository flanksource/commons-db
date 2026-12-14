// @live
// Connection storage: the file layers that override one another by namespace
// and name, and the database stores beside them. For the Connections guide's
// resolution page.
// Render with: pnpm run render:diagrams connections-storage
import type { CSSProperties } from 'react';
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { Band, flow, Mono, TONE } from './kit';

const ROW: CSSProperties = { display: 'flex', justifyContent: 'space-between', alignItems: 'stretch', gap: 40 };

export default function ConnectionsStorage() {
  return (
    <div style={canvas(1200, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 60 }}>
            <Band label="File layers, each overriding the one before" color={TONE.connection}>
              <div style={ROW}>
                <Card id={id('global')} label="global" color={TONE.connection} width={210}>
                  <Title size={16}>Shared by every tool</Title>
                  <Mono size={11} color={TONE.connection}>flanksource/connections</Mono>
                  <Line size={13}>Under ~/.config, or XDG_CONFIG_HOME when set.</Line>
                </Card>
                <Card id={id('app')} label="app" color={TONE.connection} width={210}>
                  <Title size={16}>One app's own</Title>
                  <Mono size={11} color={TONE.connection}>&lt;app&gt;/connections</Mono>
                  <Line size={13}>Under the same config directory.</Line>
                </Card>
                <Card id={id('cwd')} label="cwd" color={TONE.connection} width={210}>
                  <Title size={16}>The working directory's</Title>
                  <Mono size={11} color={TONE.connection}>./.connections</Mono>
                  <Line size={13}>Applies last.</Line>
                </Card>
                <Card id={id('effective')} label="effective" color={TONE.contract} width={290}>
                  <Title size={16}>store.Store</Title>
                  <Line size={13}>One connection per namespace and name, from the last layer that defines it. Files are read on every call.</Line>
                  <Chips>
                    <Chip color={TONE.contract}>Find</Chip>
                    <Chip color={TONE.contract}>ListConnections</Chip>
                    <Chip color={TONE.contract}>Save</Chip>
                    <Chip color={TONE.contract}>Delete</Chip>
                  </Chips>
                </Card>
              </div>
            </Band>

            <Band label="Database" color={TONE.store}>
              <div style={ROW}>
                <Card id={id('table')} label="plain rows" color={TONE.store} width={480}>
                  <Title size={16}>models.Connection in the connections table</Title>
                  <Line size={13}>Credentials are stored as values or as references that resolve when the connection is used.</Line>
                </Card>
                <Card id={id('catalog')} label="encrypted" color={TONE.store} width={480}>
                  <Title size={16}>catalog.Store</Title>
                  <Line size={13}>One organization's connections. The payload is encrypted by a Keeper and a row records the key id that opens it.</Line>
                </Card>
              </div>
            </Band>

            <Arrow from={id('global')} to={id('app')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.connection)} />
            <Arrow from={id('app')} to={id('cwd')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.connection)} />
            <Arrow from={id('cwd')} to={id('effective')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.contract)} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
