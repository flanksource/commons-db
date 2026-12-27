package tracequery

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/api"
	"github.com/flanksource/clicky/rpc"
)

// exportParam names the format an opened trace is downloaded in. It is not
// "format", which is the document format its spans are stored in.
const exportParam = "__export"

// maxPDFSpans is the largest trace laid out as a PDF.
const maxPDFSpans = 1000

// maxIndentLevels is the deepest a span is indented in the timeline. Indenting
// a chain of calls in full takes space quadratic in its length.
const maxIndentLevels = 32

type exportFormat struct{ render, mime, extension string }

var exportFormats = map[string]exportFormat{
	"ai":       {"", "text/markdown; charset=utf-8", "md"},
	"json":     {"json", "application/json", "json"},
	"markdown": {"markdown", "text/markdown; charset=utf-8", "md"},
	"html":     {"html", "text/html; charset=utf-8", "html"},
	// The trace view itself, loaded from the public clicky-ui package.
	"html-interactive": {"", "text/html; charset=utf-8", "html"},
	"pdf":              {"pdf", "application/pdf", "pdf"},
}

// ExportParameter documents the download formats of an opened trace.
func ExportParameter() rpc.OpenAPIParameter {
	return exportParameter("Download the trace as a file in this format", exportFormats)
}

func exportParameter(description string, formats map[string]exportFormat) rpc.OpenAPIParameter {
	names := []any{}
	for _, name := range slices.Sorted(maps.Keys(formats)) {
		names = append(names, name)
	}
	return rpc.OpenAPIParameter{Name: exportParam, In: "query", Description: description, Schema: &rpc.OpenAPISchema{Type: "string", Enum: names}}
}

// Export renders the trace as a json, markdown, html or pdf document. "pdf"
// needs the program to have called Use from clicky's formatters/pdf, which this
// package leaves to it.
func (d Detail) Export(format string) (string, error) {
	if format == "json" {
		data, err := json.MarshalIndent(d, "", "  ")
		return string(data), err
	}
	if format == "pdf" && len(d.Spans) > maxPDFSpans {
		return "", fmt.Errorf("a PDF holds up to %d spans and this trace has %d; export it as HTML or Markdown", maxPDFSpans, len(d.Spans))
	}
	if format == "ai" {
		return d.brief(d.origin), nil
	}
	if format == "html-interactive" {
		return d.interactivePage()
	}
	if format == "markdown" {
		return api.RenderMarkdown(d.document(documentOptions{}), api.MarkdownOptions{}), nil
	}
	return clicky.Format(traceDocument{d, format == "html"}, clicky.FormatOptions{Format: exportFormats[format].render})
}

func writeExport(w http.ResponseWriter, detail Detail, name string) {
	content, err := detail.Export(name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	writeDownload(w, exportFormats[name], "trace-"+fileSafe(detail.Summary.TraceID), content)
}

func writeDownload(w http.ResponseWriter, format exportFormat, name, content string) {
	downloadHeaders(w, format, name)
	_, _ = w.Write([]byte(content))
}
func downloadHeaders(w http.ResponseWriter, format exportFormat, name string) {
	header := w.Header()
	header.Set("Content-Type", format.mime)
	header.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name+"."+format.extension))
	// Span values are untrusted text; a download never runs as this site's page.
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy", "sandbox")
}

func fileSafe(id string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, id)
}

type documentOptions struct {
	// headingStyles are by level, for a format that does not style them itself.
	headingStyles map[int]string
	// expandable opens each span from its timeline row instead of listing them after it.
	expandable bool
}

// traceDocument is a trace as clicky's page formats read it.
type traceDocument struct {
	detail     Detail
	expandable bool
}

func (t traceDocument) Pretty() api.Text {
	return t.detail.document(documentOptions{
		headingStyles: map[int]string{1: "text-2xl font-bold", 2: "text-xl font-bold", 3: "text-base font-semibold"},
		expandable:    t.expandable,
	})
}

// document is the trace's summary, its spans as a table in call order, then
// what each span and each distinct resource recorded.
func (d Detail) document(options documentOptions) api.Text {
	s := d.Summary
	doc := api.Text{}
	block := func(content api.Textable) { doc = doc.Add(content).NewLine().NewLine() }
	heading := func(level int, title string) {
		block(api.Heading{Level: level, Content: api.Text{Content: title, Style: options.headingStyles[level]}})
	}
	heading(1, s.Operation)
	d.summary(block)

	ordered := d.callOrder()
	rows := make([]spanRow, len(ordered))
	for i, item := range ordered {
		rows[i] = spanRow{number: i + 1, depth: item.depth, span: item.span, offset: item.span.StartedAt.Sub(s.StartedAt)}
	}
	heading(2, "Timeline")
	if options.expandable {
		opened := make([]expandableSpanRow, len(rows))
		for i, row := range rows {
			opened[i] = expandableSpanRow{row}
		}
		timeline := api.NewTableFrom(opened)
		timeline.Interactive = true
		block(timeline)
	} else {
		block(api.NewTableFrom(rows))
		heading(2, "Spans")
		for _, row := range rows {
			heading(3, fmt.Sprintf("Span %d: %s", row.number, row.span.Operation))
			row.recorded(block)
		}
	}
	seen := map[string]bool{}
	for _, row := range rows {
		key, err := json.Marshal(row.span.Resource)
		if err != nil || len(row.span.Resource) == 0 || seen[string(key)] {
			continue
		}
		if len(seen) == 0 {
			heading(2, "Resources")
		}
		seen[string(key)] = true
		heading(3, row.span.Service)
		block(properties(row.span.Resource))
	}
	return doc
}

type orderedSpan struct {
	span  Span
	depth int
}

// callOrder is every span after its parent and by start among its siblings; one
// whose parent is not in the trace is a root.
func (d Detail) callOrder() []orderedSpan {
	spans := slices.Clone(d.Spans)
	slices.SortStableFunc(spans, func(a, b Span) int { return a.StartedAt.Compare(b.StartedAt) })
	held := map[string]bool{}
	for _, span := range spans {
		held[span.SpanID] = true
	}
	children, roots := map[string][]Span{}, []Span{}
	for _, span := range spans {
		if span.ParentID == "" || !held[span.ParentID] {
			roots = append(roots, span)
		} else {
			children[span.ParentID] = append(children[span.ParentID], span)
		}
	}
	ordered, visited := []orderedSpan{}, map[string]bool{}
	var visit func(Span, int)
	visit = func(span Span, depth int) {
		if visited[span.SpanID] {
			return
		}
		visited[span.SpanID] = true
		ordered = append(ordered, orderedSpan{span, depth})
		for _, child := range children[span.SpanID] {
			visit(child, depth+1)
		}
	}
	for _, span := range roots {
		visit(span, 0)
	}
	// Spans that are each other's ancestors have no root to be reached from.
	for _, span := range spans {
		visit(span, 0)
	}
	return ordered
}

type spanRow struct {
	number, depth int
	span          Span
	offset        time.Duration
}

func (spanRow) Columns() []api.ColumnDef {
	return []api.ColumnDef{{Name: "number", Label: "#"}, {Name: "span", Label: "Span"}, {Name: "service", Label: "Service"}, {Name: "start", Label: "Start"}, {Name: "duration", Label: "Duration"}, {Name: "status", Label: "Status"}}
}

func (r spanRow) Row() map[string]any {
	return map[string]any{
		"number": r.number, "span": strings.Repeat("› ", min(r.depth, maxIndentLevels)) + r.span.Operation, "service": r.span.Service,
		"start": "+" + milliseconds(ms(r.offset)), "duration": milliseconds(r.span.DurationMs), "status": cmp.Or(r.span.Status, "unset"),
	}
}

// recorded is what the span itself holds: its facts, then its attributes.
func (r spanRow) recorded(block func(api.Textable)) {
	facts := map[string]any{"Span ID": r.span.SpanID, "Service": r.span.Service, "Start": "+" + milliseconds(ms(r.offset)), "Duration": milliseconds(r.span.DurationMs), "Status": cmp.Or(r.span.Status, "unset")}
	if r.span.ParentID != "" {
		facts["Parent"] = r.span.ParentID
	}
	block(properties(facts))
	if len(r.span.Attributes) > 0 {
		block(properties(r.span.Attributes))
	}
}

// expandableSpanRow is a timeline row that opens onto what its span recorded.
type expandableSpanRow struct{ spanRow }

func (r expandableSpanRow) RowDetail() api.Textable {
	detail := api.Text{}
	r.recorded(func(content api.Textable) { detail = detail.Add(content).NewLine() })
	return detail
}

// property is one name and value, in a table so that long values wrap.
type property struct{ name, value string }

func (property) Columns() []api.ColumnDef {
	return []api.ColumnDef{{Name: "name", Label: "Name"}, {Name: "value", Label: "Value"}}
}

func (p property) Row() map[string]any { return map[string]any{"name": p.name, "value": p.value} }

func properties(values map[string]any) api.Textable {
	rows := []property{}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		text, ok := values[name].(string)
		if !ok {
			data, err := json.Marshal(values[name])
			if text = string(data); err != nil {
				text = fmt.Sprint(values[name])
			}
		}
		rows = append(rows, property{name, text})
	}
	return api.NewTableFrom(rows)
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// milliseconds is a duration to three digits, in the unit it reads best in.
func milliseconds(value float64) string {
	switch {
	case value >= 1000:
		return fmt.Sprintf("%.2f s", value/1000)
	case value >= 1 || value == 0:
		return fmt.Sprintf("%.4g ms", value)
	default:
		return fmt.Sprintf("%.3g µs", value*1000)
	}
}
