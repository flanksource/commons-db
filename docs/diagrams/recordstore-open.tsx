// @live
// What recordresults.Open wires: for each OpenOptions.Source and
// Settings.Backend, where streams are written and which file profiles read.
// For the overview and the recordresults open page.
// Render with: pnpm run render:diagrams recordstore-open
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { EdgeLabel, flow } from './kit';
import { READ, SHARED, STORE, WIDTH } from './recordstore-kit';

const rows = [
  { key: 'sqlite', source: 'Source nil, Backend sqlite', note: 'The default for a CLI', writes: '<dir>/v6/records.sqlite', reads: 'The same file', derived: false },
  { key: 'ndjson', source: 'Source nil, Backend ndjson', note: 'Local files, capped and rotated', writes: '<dir>/ndjson/<kind>/<stream>.ndjson', reads: '<dir>/v6/index.sqlite', derived: true },
  { key: 'router', source: 'Source a Router or any backend', note: 'Usually kv per tenant', writes: 'The Source', reads: '<dir>/v6/index.sqlite', derived: true },
];

export default function Open() {
  return (
    <div style={canvas(WIDTH, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 44 }}>
            {rows.map((row) => (
              <div key={row.key} style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 64 }}>
                <Card id={id(`${row.key}-in`)} label="recordresults.Open" color={SHARED} width={310}>
                  <Title size={16}>{row.source}</Title>
                  <Line size={13}>{row.note}</Line>
                </Card>
                <Card id={id(`${row.key}-w`)} label="streams written to" color={STORE} width={340}>
                  <Chips>
                    <Chip color={STORE}>{row.writes}</Chip>
                  </Chips>
                </Card>
                <Card id={id(`${row.key}-r`)} label="profiles read" color={READ} width={310}>
                  <Chips>
                    <Chip color={READ}>{row.reads}</Chip>
                  </Chips>
                  <Line size={13}>{row.derived ? 'Derived: an Indexer fills it from the source' : 'Its own index'}</Line>
                </Card>
              </div>
            ))}
            {rows.flatMap((row) => [
              <Arrow key={`${row.key}-a`} from={id(`${row.key}-in`)} to={id(`${row.key}-w`)} startAnchor="right" endAnchor="left" path="straight" {...flow(STORE)} />,
              <Arrow key={`${row.key}-b`} from={id(`${row.key}-w`)} to={id(`${row.key}-r`)} startAnchor="right" endAnchor="left" path="straight" {...flow(READ)} labels={row.derived ? { middle: <EdgeLabel>Indexer</EdgeLabel> } : undefined} />,
            ])}
          </div>
        )}
      </Diagram>
    </div>
  );
}
