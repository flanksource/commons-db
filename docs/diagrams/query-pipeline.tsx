// @live
// The stages one execution of a profile goes through, from supplied values to
// rendered rows. For the specs and profiles page.
// Render with: pnpm run render:diagrams query-pipeline
import type { CSSProperties, ReactNode } from 'react';
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, canvas, Line, Title } from './night';
import { Band, Code, EdgeLabel, flow, TONE } from './kit';

const ROW: CSSProperties = { display: 'flex', justifyContent: 'space-between', alignItems: 'stretch' };

function Stage({ id, n, title, color, children }: { id: string; n: number; title: string; color: string; children: ReactNode }) {
  return (
    <Card id={id} label={`step ${n}`} color={color} width={184}>
      <Title size={16}>{title}</Title>
      <Line size={13}>{children}</Line>
    </Card>
  );
}

export default function QueryPipeline() {
  return (
    <div style={canvas(1200, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 64 }}>
            <Band label="Before the provider" color={TONE.query}>
              <div style={ROW}>
                <Stage id={id('validate')} n={1} title="Validate" color={TONE.query}>
                  Kind, query source, limits, order, processors, columns, filters and params must all be valid.
                </Stage>
                <Stage id={id('params')} n={2} title="Resolve params" color={TONE.query}>
                  Coerce each supplied value to its type, apply defaults and <Code>template</Code>, enforce <Code>required</Code>.
                </Stage>
                <Stage id={id('render')} n={3} title="Render" color={TONE.query}>
                  Template <Code>{'{{.params.x}}'}</Code> into the query, provider options and connection.
                </Stage>
                <Stage id={id('request')} n={4} title="Build request" color={TONE.query}>
                  Add filters, order and cursor position to one <Code>ProviderRequest</Code>.
                </Stage>
                <Stage id={id('provider')} n={5} title="Provider" color={TONE.connection}>
                  Read the source through its connection and return rows or pages.
                </Stage>
              </div>
            </Band>

            <Band label="After the provider" color={TONE.contract}>
              <div style={{ ...ROW, flexDirection: 'row-reverse' }}>
                <Stage id={id('processors')} n={6} title="Processors" color={TONE.contract}>
                  Each <Code>processors</Code> entry runs in order on the raw rows.
                </Stage>
                <Stage id={id('aliases')} n={7} title="Aliases" color={TONE.contract}>
                  Ordered CEL projections, then <Code>ignore</Code> drops fields.
                </Stage>
                <Stage id={id('filters')} n={8} title="Row filters" color={TONE.contract}>
                  Hidden <Code>filters</Code> drop rows whose CEL predicates fail.
                </Stage>
                <Stage id={id('columns')} n={9} title="Columns" color={TONE.contract}>
                  Project <Code>source</Code>, <Code>cel</Code> and <Code>jsonpath</Code> into the declared columns.
                </Stage>
                <Stage id={id('styles')} n={10} title="Styles" color={TONE.store}>
                  Evaluate each column's <Code>style</Code> beside the row, never inside it.
                </Stage>
              </div>
            </Band>

            <Arrow from={id('validate')} to={id('params')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.query)} />
            <Arrow from={id('params')} to={id('render')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.query)} />
            <Arrow from={id('render')} to={id('request')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.query)} />
            <Arrow from={id('request')} to={id('provider')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.connection)} />
            <Arrow from={id('provider')} to={id('processors')} startAnchor="bottom" endAnchor="top" {...flow(TONE.contract)} labels={{ middle: <EdgeLabel>raw rows</EdgeLabel> }} />
            <Arrow from={id('processors')} to={id('aliases')} startAnchor="left" endAnchor="right" path="straight" {...flow(TONE.contract)} />
            <Arrow from={id('aliases')} to={id('filters')} startAnchor="left" endAnchor="right" path="straight" {...flow(TONE.contract)} />
            <Arrow from={id('filters')} to={id('columns')} startAnchor="left" endAnchor="right" path="straight" {...flow(TONE.contract)} />
            <Arrow from={id('columns')} to={id('styles')} startAnchor="left" endAnchor="right" path="straight" {...flow(TONE.store)} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
