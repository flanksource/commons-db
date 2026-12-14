// @live
// Recordstore architecture: how a capture reaches a backend, how readers
// follow it, and how any backend becomes pageable through a sqlite index.
// For the Recordstore guide's overview page.
// Render with: pnpm run render:diagrams recordstore-architecture
import type { CSSProperties } from 'react';
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, NIGHT, Title } from './night';
import { Band, EdgeLabel, flow } from './kit';
import { CONTRACT, EXTERNAL, READ, SHARED, STORE, WIDTH } from './recordstore-kit';

const ROW: CSSProperties = { display: 'flex', justifyContent: 'space-between', gap: 20 };

export default function RecordstoreArchitecture() {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 64 }}>
            <Band label="Write" color={EXTERNAL}>
              <div style={ROW}>
                <Card id={id('append')} label="Capture" color={EXTERNAL} width={336}>
                  <Title size={17}>AppendTyped</Title>
                  <Line>One writer per stream appends rows of one kind and gets back the seq window they were numbered into</Line>
                  <Chips>
                    <Chip>Append</Chip>
                    <Chip>Seal</Chip>
                    <Chip>Trim</Chip>
                  </Chips>
                </Card>
                <Card id={id('probe')} label="probe" color={EXTERNAL} width={336}>
                  <Title size={17}>Cursor sources</Title>
                  <Line>A manager admits one writer per source identity, drains it by cursor and seals the stream when it stops</Line>
                  <Chips>
                    <Chip>Arm</Chip>
                    <Chip>Sample</Chip>
                    <Chip>Stop</Chip>
                  </Chips>
                </Card>
                <Card id={id('owner')} label="owner + spool" color={EXTERNAL} width={336}>
                  <Title size={17}>Other processes</Title>
                  <Line>One elected owner writes a sqlite store; every other process hands its writes over a durable spool</Line>
                  <Chips>
                    <Chip>Open</Chip>
                    <Chip>Writer</Chip>
                  </Chips>
                </Card>
              </div>
            </Band>

            <Band label="Wrap" color={CONTRACT}>
              <div style={ROW}>
                <Card id={id('notifier')} label="Notifier" color={CONTRACT} width={336}>
                  <Title size={17}>Wakes followers on commit</Title>
                  <Line>Wraps any backend. Wait and Tail block until a row lands, and a recheck notices trim and expiry</Line>
                </Card>
                <Card id={id('router')} label="Router" color={CONTRACT} width={336}>
                  <Title size={17}>One backend per route</Title>
                  <Line>Resolves a tenant or environment from the call context and opens its backend once</Line>
                </Card>
                <Card id={id('settings')} label="Settings" color={CONTRACT} width={336}>
                  <Title size={17}>Where streams live</Title>
                  <Line>Reads the backend, directory and TTL from properties and resolves kv, sqlite or ndjson per caller</Line>
                </Card>
              </div>
            </Band>

            <Band label="Backends" color={STORE}>
              <div style={ROW}>
                <Card id={id('kv')} label="kv" color={SHARED} width={196} labelSize={11}>
                  <Title size={16}>cache.Store</Title>
                  <Line size={13}>Memory or valkey/redis. Shared by every process.</Line>
                </Card>
                <Card id={id('sqlite')} label="sqlite" color={STORE} width={196} labelSize={11}>
                  <Title size={16}>records.sqlite</Title>
                  <Line size={13}>A table per kind. Its own query index.</Line>
                </Card>
                <Card id={id('ndjson')} label="ndjson" color={STORE} width={196} labelSize={11}>
                  <Title size={16}>A file per stream</Title>
                  <Line size={13}>Capped, rotated, sealed to gzip, zstd, zip or parquet.</Line>
                </Card>
                <Card id={id('duckdb')} label="duckdb" color={STORE} width={196} labelSize={11}>
                  <Title size={16}>records.duckdb</Title>
                  <Line size={13}>Three generic tables. Own module, cgo.</Line>
                </Card>
                <Card id={id('chunklog')} label="chunklog" color={STORE} width={196} labelSize={11}>
                  <Title size={16}>Object storage</Title>
                  <Line size={13}>Multi-writer chunks with global seqs.</Line>
                </Card>
              </div>
            </Band>

            <Band label="Read" color={READ}>
              <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 72 }}>
                <Card id={id('indexer')} label="Indexer" color={READ} width={312}>
                  <Title size={17}>Ensure(stream)</Title>
                  <Line>Copies the rows a source gained since the last call, by seq, and mirrors its trim, expiry and seal</Line>
                </Card>
                <Card id={id('index')} label="index.sqlite" color={READ} width={312}>
                  <Title size={17}>Derived index</Title>
                  <Line>Dropped and rebuilt from the source whenever it disagrees. records.sqlite is its own index.</Line>
                </Card>
                <Card id={id('registry')} label="recordresults" color={READ} width={312}>
                  <Title size={17}>sql profiles</Title>
                  <Line>One read-only profile per result type: paging, filters, search, export and follow</Line>
                </Card>
              </div>
            </Band>

            <Arrow from={id('indexer')} to={id('index')} startAnchor="right" endAnchor="left" path="straight" {...flow(READ)} labels={{ middle: <EdgeLabel>Import</EdgeLabel> }} />
            <Arrow from={id('index')} to={id('registry')} startAnchor="right" endAnchor="left" path="straight" {...flow(READ)} labels={{ middle: <EdgeLabel>ReadDSN</EdgeLabel> }} />
          </div>
        )}
      </Diagram>
    </div>
  );
}
