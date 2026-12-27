// @live
// SQL address building: a URL or a host, port and database becomes a driver
// DSN, the stored credentials are applied to it and the driver opens the
// database. For the SQL connection pages.
// Render with: pnpm run render:diagrams connections-sql-address
import type { CSSProperties } from 'react';
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, canvas, Line, NIGHT, Title } from './night';
import { EdgeLabel, flow, Mono, TONE } from './kit';

const ROW: CSSProperties = { display: 'flex', justifyContent: 'space-between', alignItems: 'stretch', gap: 32 };

function Shape({ type, dsn }: { type: string; dsn: string }) {
  return (
    <div style={{ display: 'flex', alignItems: 'baseline', gap: 10, marginTop: 8 }}>
      <span style={{ width: 84, fontSize: 12, color: NIGHT.muted }}>{type}</span>
      <Mono size={12} color={TONE.connection}>{dsn}</Mono>
    </div>
  );
}

export default function ConnectionsSqlAddress() {
  return (
    <div style={canvas(1200, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={ROW}>
            <Card id={id('fields')} label="Fields" color={TONE.connection} width={210}>
              <Title size={16}>What is stored</Title>
              <Line size={13}>A url, or the properties host, port and database. The username and password are kept apart.</Line>
              <div style={{ marginTop: 12 }}>
                <Mono size={12} color={TONE.connection}>url</Mono>
                <Mono size={12} color={NIGHT.muted}>or</Mono>
                <Mono size={12} color={TONE.connection}>host, port, database</Mono>
              </div>
            </Card>

            <Card id={id('address')} label="address()" color={TONE.contract} width={380}>
              <Title size={16}>The driver address</Title>
              <Line size={13}>A url is used as given and wins over the fields. Otherwise host and database are required and the port must be 1 to 65535.</Line>
              <div style={{ marginTop: 10 }}>
                <Shape type="postgres" dsn="postgres://host/db" />
                <Shape type="mysql" dsn="tcp(host)/db" />
                <Shape type="sql_server" dsn="sqlserver://host?database=db" />
                <Shape type="clickhouse" dsn="clickhouse://host/db" />
              </div>
            </Card>

            <Card id={id('credentials')} label="Credentials" color={TONE.external} width={210}>
              <Title size={16}>connectionString()</Title>
              <Line size={13}>A stored username or password replaces the one in the address, using each driver's own parser.</Line>
            </Card>

            <Card id={id('driver')} label="Driver" color={TONE.query} width={160}>
              <Title size={16}>*sql.DB</Title>
              <div style={{ marginTop: 10 }}>
                <Mono size={12} color={TONE.query}>pgx</Mono>
                <Mono size={12} color={TONE.query}>mysql</Mono>
                <Mono size={12} color={TONE.query}>sqlserver</Mono>
                <Mono size={12} color={TONE.query}>clickhouse</Mono>
                <Mono size={12} color={TONE.query}>sqlite</Mono>
              </div>
            </Card>

            <Arrow from={id('fields')} to={id('address')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.connection)} />
            <Arrow from={id('address')} to={id('credentials')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.contract)} labels={{ middle: <EdgeLabel>DSN</EdgeLabel> }} />
            <Arrow from={id('credentials')} to={id('driver')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.external)} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
