package tracequery

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/clicky/api"
)

// origin is the index a trace was read from, as a reader who queries it
// themselves needs it.
type origin struct {
	address, index, traceIDField, spanIDField, timeField string
}

// origin is where the traces of r are read, or nil when the host reads them.
func (s Service) origin(ctx context.Context, r Request) (*origin, error) {
	if s.Read != nil {
		return nil, nil
	}
	source, err := s.source(ctx, r)
	if err != nil {
		return nil, err
	}
	return &origin{
		address: source.index.Address, index: source.index.Name, traceIDField: source.traceIDField,
		spanIDField: source.spanIDField, timeField: source.definition.Fields["timestamp"].Source,
	}, nil
}

// groupMin is how many database calls in a row are listed as one line, as the
// trace view does.
const groupMin = 3

// brief is the trace for an AI chat: where to query it for more, its spans in
// outline, and only the root span in full.
func (d Detail) brief(from *origin) string {
	s := d.Summary
	doc := api.Text{}
	block := func(content api.Textable) { doc = doc.Add(content).NewLine().NewLine() }
	heading := func(level int, title string) { block(api.Heading{Level: level, Content: api.Text{Content: title}}) }

	heading(1, "Trace "+s.Operation)
	d.summary(block)
	if from != nil {
		heading(2, "Query it")
		block(properties(map[string]any{
			"Backend": "OpenSearch at " + from.address, "Index": from.index,
			"Trace ID field": from.traceIDField, "Span ID field": from.spanIDField, "Time field": from.timeField,
		}))
		block(api.Text{Content: "Every span, with all attributes (the cluster may ask for credentials). Add a term on the span ID field for one span:"})
		block(api.CodeBlock("http", from.request(s.TraceID, len(d.Spans))))
	}

	ordered := d.callOrder()
	heading(2, "Spans")
	block(api.NewTableFrom(d.outline(ordered)))

	if len(ordered) > 0 {
		root := ordered[0].span
		heading(2, "Root span "+root.SpanID)
		for _, part := range []struct {
			title  string
			values map[string]any
		}{{"Attributes", root.Attributes}, {"Resource", root.Resource}} {
			if len(part.values) > 0 {
				heading(3, part.title)
				block(properties(part.values))
			}
		}
	}
	return api.RenderMarkdown(doc, api.MarkdownOptions{})
}

func (o origin) request(traceID string, spans int) string {
	// Of strings, numbers, maps and slices, which always marshal.
	body, _ := json.MarshalIndent(map[string]any{
		"size": min(max(spans, 1), 10000), "query": map[string]any{"term": map[string]any{o.traceIDField: traceID}},
		"sort": []any{map[string]any{o.timeField: "asc"}},
	}, "", "  ")
	return fmt.Sprintf("POST %s/%s/_search\nContent-Type: application/json\n\n%s", strings.TrimSuffix(o.address, "/"), o.index, body)
}

type outlineRow struct {
	spanRow
	spanID string
}

func (r outlineRow) Columns() []api.ColumnDef {
	return append(r.spanRow.Columns()[1:], api.ColumnDef{Name: "id", Label: "Span ID"})
}

func (r outlineRow) Row() map[string]any {
	row := r.spanRow.Row()
	row["id"] = r.spanID
	return row
}

// outline is a line for each span, and one for each run of groupMin or more
// database calls next to each other.
func (d Detail) outline(ordered []orderedSpan) []outlineRow {
	rows := []outlineRow{}
	isCall := func(i, depth int) bool {
		if i >= len(ordered) || ordered[i].depth != depth || ordered[i].span.Attributes["db.system"] == nil {
			return false
		}
		return i+1 == len(ordered) || ordered[i+1].depth <= depth
	}
	for i := 0; i < len(ordered); {
		item, end := ordered[i], i
		for isCall(end, item.depth) {
			end++
		}
		row := outlineRow{spanRow{depth: item.depth, span: item.span, offset: item.span.StartedAt.Sub(d.Summary.StartedAt)}, item.span.SpanID}
		if end-i >= groupMin {
			calls := ordered[i:end]
			row.span = combined(calls)
			row.spanID += " … " + calls[len(calls)-1].span.SpanID
			i = end
		} else {
			i++
		}
		rows = append(rows, row)
	}
	return rows
}

// combined is a run of database calls as one span: their time added up, and how
// many of each operation there were.
func combined(calls []orderedSpan) Span {
	counts, services, busy, failed := map[string]int{}, map[string]bool{}, 0.0, 0
	for _, call := range calls {
		counts[call.span.Operation]++
		services[call.span.Service] = true
		busy += call.span.DurationMs
		if isError(call.span.Status) {
			failed++
		}
	}
	names := slices.SortedFunc(maps.Keys(counts), func(a, b string) int { return cmp.Or(counts[b]-counts[a], strings.Compare(a, b)) })
	for i, name := range names {
		names[i] = fmt.Sprintf("%s ×%d", name, counts[name])
	}
	span := Span{Operation: fmt.Sprintf("%d DB calls: %s", len(calls), strings.Join(names, ", ")), Service: strings.Join(slices.Sorted(maps.Keys(services)), ", "), DurationMs: busy}
	if failed > 0 {
		span.Status = fmt.Sprintf("%d errors", failed)
	}
	return span
}

// summary is what the trace is, in one table.
func (d Detail) summary(block func(api.Textable)) {
	s := d.Summary
	block(properties(map[string]any{
		"Trace ID": s.TraceID, "Started": s.StartedAt.UTC().Format(time.RFC3339Nano), "Duration": milliseconds(s.DurationMs),
		"Spans": len(d.Spans), "Errors": s.Errors, "Services": strings.Join(s.Services, ", "),
	}))
	if len(d.MissingParents) > 0 {
		block(api.Text{Content: fmt.Sprintf("Partial trace: %d parent spans are missing from this source.", len(d.MissingParents))})
	}
}
