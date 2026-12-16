// @live
// Query architecture: a profile and its parameters go through the engine to a
// provider, which reads one source through a connection; processors and row
// transforms then shape pages or a stream. For the Query kinds overview.
// Render with: pnpm run render:diagrams query-architecture
import type { CSSProperties } from 'react';
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { Band, EdgeLabel, flow, TONE } from './kit';

const ROW: CSSProperties = { display: 'flex', justifyContent: 'space-between', alignItems: 'stretch', gap: 28 };
const W = 252;
const W3 = 336;

export default function QueryArchitecture() {
  return (
    <div style={canvas(1200, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 64 }}>
            <Band label="Read" color={TONE.query}>
              <div style={ROW}>
                <Card id={id('profile')} label="Profile" color={TONE.query} width={W}>
                  <Title size={17}>spec + parameters</Title>
                  <Line size={13}>A YAML or Go profile: provider, connection, query, params, columns, order.</Line>
                  <Chips>
                    <Chip>provider.type</Chip>
                    <Chip>query</Chip>
                    <Chip>params</Chip>
                  </Chips>
                </Card>
                <Card id={id('engine')} label="Engine" color={TONE.query} width={W}>
                  <Title size={17}>query.Execute</Title>
                  <Line size={13}>Validates, resolves params, renders the query and builds one ProviderRequest.</Line>
                  <Chips>
                    <Chip>ExecutePages</Chip>
                    <Chip>ExecuteStream</Chip>
                  </Chips>
                </Card>
                <Card id={id('provider')} label="Provider" color={TONE.query} width={W}>
                  <Title size={17}>registered by name</Title>
                  <Line size={13}>Turns the request into one native call and returns rows or pages of them.</Line>
                  <Chips>
                    <Chip>sql</Chip>
                    <Chip>prometheus</Chip>
                    <Chip>k8s</Chip>
                  </Chips>
                </Card>
                <Card id={id('connection')} label="Connection" color={TONE.connection} width={W}>
                  <Title size={17}>connection://name</Title>
                  <Line size={13}>Resolves the URL and credentials and builds the client the provider uses.</Line>
                </Card>
                <Card id={id('source')} label="Source" color={TONE.external} width={W}>
                  <Title size={17}>the system of record</Title>
                  <Line size={13}>A database, metrics store, log index, API or command.</Line>
                </Card>
              </div>
            </Band>

            <Band label="Shape" color={TONE.contract}>
              <div style={ROW}>
                <Card id={id('processors')} label="Processors" color={TONE.contract} width={W3}>
                  <Title size={17}>post-query steps</Title>
                  <Line size={13}>Fold, merge or parse rows. A page-capable processor can carry state in the cursor.</Line>
                  <Chips>
                    <Chip>cel.dedupe</Chip>
                    <Chip>cel.batch</Chip>
                    <Chip>logs.parse</Chip>
                  </Chips>
                </Card>
                <Card id={id('transform')} label="Row transforms" color={TONE.contract} width={W3}>
                  <Title size={17}>aliases, filters, columns</Title>
                  <Line size={13}>CEL projections, row predicates and the declared output columns and styles.</Line>
                </Card>
                <Card id={id('output')} label="Output" color={TONE.store} width={W3}>
                  <Title size={17}>pages or a session</Title>
                  <Line size={13}>Pages carry a cursor, a total and a has-more flag. A session streams a tail or a sampled snapshot to subscribers.</Line>
                </Card>
              </div>
            </Band>

            <Arrow from={id('profile')} to={id('engine')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.query)} />
            <Arrow from={id('engine')} to={id('provider')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.query)} />
            <Arrow from={id('provider')} to={id('connection')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.connection)} />
            <Arrow from={id('connection')} to={id('source')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.external)} />
            <Arrow from={id('provider')} to={id('processors')} startAnchor="bottom" endAnchor="top" {...flow(TONE.contract)} labels={{ middle: <EdgeLabel>rows</EdgeLabel> }} />
            <Arrow from={id('processors')} to={id('transform')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.contract)} />
            <Arrow from={id('transform')} to={id('output')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.store)} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
