// @live
// The registered query kinds grouped by what they read, with what each group
// can do natively. For the Query kinds overview.
// Render with: pnpm run render:diagrams query-kinds
import { Card, Chip, Chips, canvas, Line, NIGHT, Title } from './night';
import { Note, TONE } from './kit';

const W = 204;

function Kind({ label, title, note, kinds, color = TONE.query }: { label: string; title: string; note: string; kinds: string[]; color?: string }) {
  return (
    <Card id={`kind-${label}`} label={label} color={color} width={W}>
      <Title size={16}>{title}</Title>
      <Line size={13}>{note}</Line>
      <Chips>
        {kinds.map((kind) => (
          <Chip key={kind} color={color}>
            {kind}
          </Chip>
        ))}
      </Chips>
    </Card>
  );
}

export default function QueryKinds() {
  return (
    <div style={canvas(1200, '48px 48px')}>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'stretch' }}>
        <Kind label="SQL" title="Rows from a database" note="Wrapped for filters, order and offset or cursor paging. Exact totals." kinds={['sql', 'postgres', 'mysql', 'sqlserver', 'clickhouse', 'sqlite', 'postgrest']} />
        <Kind label="Metrics" title="Samples over a range" note="One row per sample, or metric SQL over the range. Paged from a snapshot." kinds={['prometheus', 'cloudwatchmetrics']} />
        <Kind label="Logs" title="Lines from a log store" note="Rows keyed timestamp and message. Loki and Kubernetes can tail." kinds={['loki', 'k8s', 'cloudwatch', 'gcpcloudlogging', 'azureloganalytics', 'bigquery']} />
        <Kind label="Documents" title="Indexed documents and spans" note="Filters, sort, scroll or point-in-time paging, and a poll tail." kinds={['opensearch', 'opentelemetry', 'jaeger']} />
        <Kind label="Generic" title="Any JSON source" note="One request or one command whose JSON output becomes rows." kinds={['http', 'exec']} />
      </div>
      <div style={{ marginTop: 28, display: 'flex', flexDirection: 'column', gap: 6 }}>
        <Note style={{ color: NIGHT.muted }}>Native filters and sort: the SQL kinds, k8s, opensearch and opentelemetry. Sort without filters: prometheus and cloudwatchmetrics.</Note>
        <Note>A kind with no paging of its own is read whole and sliced into pages by offset. k8s pages by cursor only.</Note>
      </div>
    </div>
  );
}
