// @live
// Reference resolution: the forms a connection reference takes, the steps
// HydrateConnection runs over a record and the value sources a reference can
// name. For the Connections guide's resolution page.
// Render with: pnpm run render:diagrams connections-resolution
import type { CSSProperties } from 'react';
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, NIGHT, Title } from './night';
import { EdgeLabel, flow, Mono, Step, TONE } from './kit';

const ROW: CSSProperties = { display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 56 };

function Stage({ n, children }: { n: number; children: string }) {
  return (
    <div style={{ display: 'flex', alignItems: 'flex-start', gap: 10, marginTop: 12 }}>
      <Step n={n} color={TONE.contract} />
      <div style={{ fontSize: 14, lineHeight: 1.45, color: NIGHT.text }}>{children}</div>
    </div>
  );
}

export default function ConnectionsResolution() {
  return (
    <div style={canvas(1200, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={ROW}>
            <Card id={id('reference')} label="Reference" color={TONE.connection} width={280}>
              <Title size={17}>HydrateConnectionByURL</Title>
              <Line>A string names a connection. The resolver finds the record; an unknown scheme is read as an inline URL.</Line>
              <div style={{ marginTop: 14, display: 'flex', flexDirection: 'column', gap: 4 }}>
                <Mono size={12} color={TONE.connection}>connection://orders</Mono>
                <Mono size={12} color={TONE.connection}>connection://acme/orders</Mono>
                <Mono size={12} color={TONE.connection}>9b2f0a64-… (uuid)</Mono>
                <Mono size={12} color={NIGHT.muted}>postgres://user@db/orders</Mono>
              </div>
            </Card>

            <Card id={id('hydrate')} label="Hydrate" color={TONE.contract} width={400}>
              <Title size={17}>HydrateConnection</Title>
              <Stage n={1}>Select the cluster the references are read through, from the kubeconfig and kubecontext properties.</Stage>
              <Stage n={2}>Resolve url, username, password, certificate, every property and every secrets entry.</Stage>
              <Stage n={3}>Trim spaces around the url, username and password.</Stage>
              <Stage n={4}>Expand a workload URL such as svc:// or portforward:// into an address.</Stage>
              <Stage n={5}>Render $(username) and {'{{ }}'} templates in the tagged fields.</Stage>
            </Card>

            <Card id={id('sources')} label="Value sources" color={TONE.external} width={280}>
              <Title size={17}>types.EnvVar</Title>
              <Line>Each reference is read once and cached, scoped to the cluster and principal that read it.</Line>
              <Chips>
                <Chip color={TONE.external}>secret://name/key</Chip>
                <Chip color={TONE.external}>configmap://name/key</Chip>
                <Chip color={TONE.external}>helm://release/path</Chip>
                <Chip color={TONE.external}>serviceaccount://name</Chip>
                <Chip color={TONE.external}>op://vault/item/field</Chip>
                <Chip>literal</Chip>
              </Chips>
            </Card>

            <Arrow from={id('reference')} to={id('hydrate')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.connection)} labels={{ middle: <EdgeLabel>record</EdgeLabel> }} />
            <Arrow from={id('hydrate')} to={id('sources')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.contract)} labels={{ middle: <EdgeLabel>per value</EdgeLabel> }} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
