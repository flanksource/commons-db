package query

import (
	"fmt"
	"slices"
)

// TraceScopeKey narrows a traces profile to the spans of one trace. It is a
// request scope rather than a filter control: a trace id is what a listing row
// opens, never a value someone picks from the filter bar, so it stays out of
// FilterBindings while every other filter.* key still applies beside it.
const TraceScopeKey = ColumnFilterPrefix + "trace_id"

// ColumnKindTraceID marks the one column of a span profile that holds the trace
// id, in the interactive table document. It is set by the server when the
// result is rendered — never declared in a profile — because which column that
// is depends on the index behind the profile.
const ColumnKindTraceID ColumnKind = "trace_id"

// hasSpanRows reports whether the profile's rows are spans, whichever way it is
// presented: a traces render, a canonical span search, or an OpenTelemetry
// provider shown as a plain table.
func (p Profile) hasSpanRows() bool {
	return p.RenderMode() == RenderTraces || p.Search != nil || p.Provider.Type == "opentelemetry"
}

// traceScopeBinding resolves the trace id the way any column filter on the
// canonical trace_id column would be, so a canonical search and a raw span
// mapping each reach the field their own layout names.
func (p Profile) traceScopeBinding() (ColumnFilterBinding, bool, error) {
	if !p.hasSpanRows() {
		return ColumnFilterBinding{}, false, nil
	}
	column := ColumnDef{
		Name: "trace_id", Label: "Trace ID", Type: ColumnTypeString,
		Filter: &ColumnFilterDef{Kind: ColumnFilterKindExact},
	}
	return resolveColumnFilterBinding(p, column)
}

// TraceIDColumn is the name of the declared column holding the trace id, found
// through the same field the trace scope filters on, or "" when the profile has
// no trace scope or declares no column reading that field.
func (p Profile) TraceIDColumn() (string, error) {
	scope, ok, err := p.traceScopeBinding()
	if err != nil || !ok {
		return "", err
	}
	for _, column := range p.Columns {
		if column.Name == scope.Field || column.Source == scope.Field {
			return column.Name, nil
		}
	}
	return "", nil
}

// markTraceIDColumn returns the profile with its trace id column's Kind set to
// ColumnKindTraceID, which is how a table learns which cell opens a trace. A
// traces render needs no marking: it is already the trace view.
func (p Profile) markTraceIDColumn() (Profile, error) {
	if p.RenderMode() == RenderTraces {
		return p, nil
	}
	name, err := p.TraceIDColumn()
	if err != nil || name == "" {
		return p, err
	}
	p.Columns = slices.Clone(p.Columns)
	index := slices.IndexFunc(p.Columns, func(column ColumnDef) bool { return column.Name == name })
	if kind := p.Columns[index].Kind; kind != "" && kind != ColumnKindTraceID {
		return p, fmt.Errorf("column %q holds the trace id but is declared kind %q", name, kind)
	}
	p.Columns[index].Kind = ColumnKindTraceID
	return p, nil
}

// WithTraceDocument adds the hidden `_trace` column, the canonical span a row
// carries, which a trace view reads in place of the table's own cells. It is
// what a request scoped to one trace asks for; a listing leaves it out so each
// row does not carry its span twice.
func (p Profile) WithTraceDocument() Profile {
	if slices.ContainsFunc(p.Columns, func(column ColumnDef) bool { return column.Name == "_trace" }) {
		return p
	}
	p.Columns = append(slices.Clone(p.Columns), ColumnDef{Name: "_trace", Hidden: true, Type: ColumnTypeJSON})
	return p
}
