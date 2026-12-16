// Shared layout for the worked-example diagrams: one producer appending one
// kind, fanned out to the two backends Settings.Resolve picks between. Each
// example fills the cards with what that capture stores. No `// @live` line:
// this file is imported, not rendered.
import type { ReactNode } from 'react';
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, NIGHT, Title } from './night';
import { Code, EdgeLabel, Field, Fields, flow, StepLine } from './kit';
import { Path, SHARED, STORE, WIDTH } from './recordstore-kit';

export interface CaptureProps {
  producer: { label: string; title: string; steps: ReactNode[] };
  kind: { name: string; declared: Array<[string, string]> };
  sqlite: { path: string; table: string; notes: ReactNode[] };
  kv: { prefix: string; keys: Array<[string, string]> };
}

export function Capture({ producer, kind, sqlite, kv }: CaptureProps) {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 48 }}>
            <Card id={id('producer')} label={producer.label} color={STORE} width={360}>
              <Title size={17}>{producer.title}</Title>
              {producer.steps.map((step, at) => (
                <StepLine key={at} n={at + 1} color={STORE}>{step}</StepLine>
              ))}
            </Card>

            <Card id={id('kind')} label={`kind ${kind.name}`} color={SHARED} width={300}>
              <Fields>
                {kind.declared.map(([name, note]) => (
                  <Field key={name} name={name} note={note} />
                ))}
              </Fields>
            </Card>

            <div style={{ display: 'flex', flexDirection: 'column', gap: 40, width: 400 }}>
              <Card id={id('sqlite')} label="records.sqlite · no valkey L2" color={STORE} width={400}>
                <Path size={12} color={NIGHT.muted}>{sqlite.path}</Path>
                <Chips>
                  <Chip color={STORE}>{sqlite.table}</Chip>
                </Chips>
                {sqlite.notes.map((note, at) => (
                  <Line key={at} size={13}>{note}</Line>
                ))}
              </Card>
              <Card id={id('kv')} label="valkey · kv" color={SHARED} width={400}>
                <Path size={12} color={NIGHT.muted}>{kv.prefix}</Path>
                <Fields>
                  {kv.keys.map(([key, note]) => (
                    <Field key={key} name={key} note={note} />
                  ))}
                </Fields>
              </Card>
            </div>

            <Arrow from={id('producer')} to={id('kind')} startAnchor="right" endAnchor="left" path="straight" {...flow(STORE)} />
            <Arrow from={id('kind')} to={id('sqlite')} startAnchor="right" endAnchor="left" {...flow(STORE)} />
            <Arrow from={id('kind')} to={id('kv')} startAnchor="right" endAnchor="left" {...flow(SHARED)} />
          </div>
        )}
      </Diagram>
    </div>
  );
}

export { Code };
