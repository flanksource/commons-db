package tracequery

import (
	"errors"
	"fmt"
	"slices"
)

// maxExtraFilters is how many span filters a search takes beside its own.
const maxExtraFilters = 3

// SpanFilter is what one span meets, every part of it at once.
type SpanFilter struct {
	Services    Modes  `json:"services,omitempty" clicky:"title=Services,desc=The span's service: each included or excluded"`
	Operations  Modes  `json:"operations,omitempty" clicky:"title=Operations,desc=The span's operation: each included or excluded"`
	Statuses    Modes  `json:"statuses,omitempty" clicky:"title=Statuses,desc=error or ok: each included or excluded"`
	Attributes  Modes  `json:"attributes,omitempty" clicky:"title=Attributes,desc=Span or resource attributes: key, key=value or a value with * wildcards, each included or excluded"`
	MinDuration string `json:"minDuration,omitempty" clicky:"title=Minimum span duration,desc=Duration such as 100ms or 2s"`
	MaxDuration string `json:"maxDuration,omitempty" clicky:"title=Maximum span duration,desc=Duration such as 100ms or 2s"`
}

func (f SpanFilter) empty() bool {
	return len(f.Services)+len(f.Operations)+len(f.Statuses)+len(f.Attributes) == 0 && f.MinDuration == "" && f.MaxDuration == ""
}

func (f SpanFilter) validate() error {
	min, err := duration(f.MinDuration)
	if err != nil {
		return err
	}
	max, err := duration(f.MaxDuration)
	if err != nil {
		return err
	}
	if f.MaxDuration != "" && max < min {
		return fmt.Errorf("maximum duration must be at least minimum duration")
	}
	anyValue := func(string) error { return nil }
	return errors.Join(f.Services.validate("service", anyValue), f.Operations.validate("operation", anyValue), f.Statuses.validate("status", validStatus), f.Attributes.validate("attribute", validAttribute))
}

// matches reports whether span meets f, which must be valid.
func (f SpanFilter) matches(span Span) bool {
	min, _ := duration(f.MinDuration)
	max, _ := duration(f.MaxDuration)
	return span.DurationMs >= min && (f.MaxDuration == "" || span.DurationMs <= max) &&
		f.Services.pass(func(service string) bool { return service == span.Service }) &&
		f.Operations.pass(func(operation string) bool { return operation == span.Operation }) &&
		f.Statuses.pass(func(status string) bool { return (status == "error") == isError(span.Status) }) &&
		f.Attributes.passAttributes(span)
}

// own is the filter r's own fields make.
func (r Request) own() SpanFilter {
	return SpanFilter{Services: r.Services, Operations: r.Operations, Statuses: r.Statuses, Attributes: r.Attributes, MinDuration: r.MinDuration, MaxDuration: r.MaxDuration}
}

// filters are every filter a trace must have a span for, in the window.
func (r Request) filters() []SpanFilter {
	return slices.DeleteFunc(append([]SpanFilter{r.own()}, r.And...), SpanFilter.empty)
}

// passes reports whether each filter is met by some span of a trace in the window.
func (r Request) passes(trace []Span) bool {
	return !slices.ContainsFunc(r.filters(), func(filter SpanFilter) bool {
		return !slices.ContainsFunc(trace, func(span Span) bool { return InWindow(span, r) && filter.matches(span) })
	})
}
