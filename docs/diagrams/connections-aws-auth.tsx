// @live
// AWS credential resolution: the first base credential that matches, the
// optional AssumeRole layered over it and the region the session needs. For the
// AWS connection page.
// Render with: pnpm run render:diagrams connections-aws-auth
import type { CSSProperties } from 'react';
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { Band, EdgeLabel, flow, TONE } from './kit';

const ROW: CSSProperties = { display: 'flex', justifyContent: 'space-between', alignItems: 'stretch', gap: 32 };

export default function ConnectionsAwsAuth() {
  return (
    <div style={canvas(1200, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 56 }}>
            <div id={id('base')}>
              <Band label="Base credentials: the first that applies" color={TONE.connection}>
                <div style={ROW}>
                  <Card id={id('static')} label="1 static" color={TONE.connection} width={320}>
                    <Title size={16}>accessKey and secretKey</Title>
                    <Line size={13}>Set on the connection, with an optional sessionToken. Used as given.</Line>
                  </Card>
                  <Card id={id('hook')} label="2 hook" color={TONE.contract} width={320}>
                    <Title size={16}>awssdk.Install()</Title>
                    <Line size={13}>When the application registered the hook, the AWS SDK default chain: shared profiles, SSO and credential_process.</Line>
                  </Card>
                  <Card id={id('chain')} label="3 built in" color={TONE.store} width={320}>
                    <Title size={16}>awssigv4.DefaultChain</Title>
                    <Chips>
                      <Chip>AWS_ACCESS_KEY_ID</Chip>
                      <Chip>web identity</Chip>
                      <Chip>container</Chip>
                      <Chip>IMDSv2</Chip>
                    </Chips>
                  </Card>
                </div>
              </Band>
            </div>

            <div style={ROW}>
              <Card id={id('assume')} label="optional" color={TONE.external} width={520}>
                <Title size={16}>assumeRole</Title>
                <Line size={13}>An STS AssumeRole call signed with the base credentials. STS always uses the AWS endpoint, never the connection's endpoint override.</Line>
              </Card>
              <Card id={id('session')} label="session" color={TONE.query} width={520}>
                <Title size={16}>cloudaws.Session</Title>
                <Line size={13}>Region, endpoint, TLS setting and cached credentials. The region is the connection's, else AWS_REGION, else AWS_DEFAULT_REGION, else the hook's; with none the call fails.</Line>
              </Card>
            </div>

            <Arrow from={id('base')} to={id('assume')} startAnchor={{ position: 'bottom', offset: { x: -292 } }} endAnchor="top" path="straight" {...flow(TONE.connection)} labels={{ middle: <EdgeLabel>base provider</EdgeLabel> }} />
            <Arrow from={id('assume')} to={id('session')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.external)} labels={{ middle: <EdgeLabel>provider</EdgeLabel> }} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
