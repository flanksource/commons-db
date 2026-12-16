// @live
// Kubernetes cluster selection: the kubeconfig sources a connection can name,
// the cloud cluster types and the client they produce. For the Kubernetes
// connection page.
// Render with: pnpm run render:diagrams connections-kubernetes
import type { CSSProperties } from 'react';
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, canvas, Line, Title } from './night';
import { Band, EdgeLabel, flow, Mono, TONE } from './kit';

const GRID: CSSProperties = { display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 24 };
const STACK: CSSProperties = { display: 'flex', flexDirection: 'column', gap: 24 };

export default function ConnectionsKubernetes() {
  return (
    <div style={canvas(1200, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 64 }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'stretch', gap: 48 }}>
              <div id={id('kubeconfig')} style={{ width: 542 }}>
                <Band label="KubeconfigConnection.Populate: first that applies" color={TONE.connection} style={{ height: '100%', boxSizing: 'border-box' }}>
                  <div style={GRID}>
                    <Card id={id('named')} label="1 connection" color={TONE.connection} width={235}>
                      <Title size={16}>A stored connection</Title>
                      <Line size={13}>Its certificate, kubecontext and kubeconfig properties replace the caller's.</Line>
                    </Card>
                    <Card id={id('file')} label="2 file" color={TONE.connection} width={235}>
                      <Title size={16}>A kubeconfig path</Title>
                      <Mono size={11} color={TONE.connection}>properties.kubeconfig</Mono>
                      <Line size={13}>A file on the server. With certificate content too, the call fails.</Line>
                    </Card>
                    <Card id={id('content')} label="3 content" color={TONE.connection} width={235}>
                      <Title size={16}>Kubeconfig content</Title>
                      <Mono size={11} color={TONE.connection}>certificate</Mono>
                      <Line size={13}>An EnvVar holding the YAML, or a reference to it.</Line>
                    </Card>
                    <Card id={id('ambient')} label="4 ambient" color={TONE.store} width={235}>
                      <Title size={16}>The default client</Title>
                      <Line size={13}>$KUBECONFIG, ~/.kube/config or the in-cluster service account. A kubecontext alone picks a context of the default config.</Line>
                    </Card>
                  </div>
                </Band>
              </div>

              <div id={id('cloud')} style={{ width: 488 }}>
                <Band label="Cloud clusters: each builds its own client" color={TONE.external} style={{ height: '100%', boxSizing: 'border-box' }}>
                  <div style={STACK}>
                    <Card id={id('eks')} label="eks" color={TONE.external} width={440}>
                      <Title size={16}>EKSConnection</Title>
                      <Line size={13}>DescribeCluster for the endpoint and CA, and a bearer token signed with the session's credentials.</Line>
                    </Card>
                    <Card id={id('gke')} label="gke" color={TONE.external} width={440}>
                      <Title size={16}>GKEConnection</Title>
                      <Line size={13}>GetCluster for the endpoint and CA, and an OAuth token from the service account.</Line>
                    </Card>
                    <Card id={id('cnrm')} label="cnrm" color={TONE.external} width={440}>
                      <Title size={16}>CNRMConnection</Title>
                      <Line size={13}>Reads a ContainerCluster resource through a GKE cluster and connects to the cluster it describes.</Line>
                    </Card>
                  </div>
                </Band>
              </div>
            </div>

            <Card id={id('client')} label="result" color={TONE.query} width={1104}>
              <Title size={16}>kubernetes.Interface and *rest.Config</Title>
              <Line size={13}>Used to read secrets, run discovery and logs queries, and to expand workload URLs.</Line>
            </Card>

            <Arrow from={id('kubeconfig')} to={id('client')} startAnchor="bottom" endAnchor={{ position: 'top', offset: { x: -200 } }} path="straight" {...flow(TONE.connection)} labels={{ middle: <EdgeLabel>client</EdgeLabel> }} />
            <Arrow from={id('cloud')} to={id('client')} startAnchor="bottom" endAnchor={{ position: 'top', offset: { x: 200 } }} path="straight" {...flow(TONE.external)} labels={{ middle: <EdgeLabel>client</EdgeLabel> }} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
