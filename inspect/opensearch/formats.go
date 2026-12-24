package opensearchinspect

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"
)

const (
	SignalTraces = "traces"
	SignalLogs   = "logs"

	// maxFormatCandidates bounds how many index families one detection reads.
	maxFormatCandidates = 50
	formatConcurrency   = 4
)

// Format is a known way of storing logs or traces, recognised by the fields an
// index maps and never by its name.
type Format struct {
	Name   string
	Title  string
	Signal string
	// Requires lists the fields that identify the format; each entry is met by
	// any one of its alternatives.
	Requires [][]string
}

// Formats is every known format, most specific first: an index is reported as
// the first one it satisfies.
var Formats = []Format{
	{Name: "jaeger", Title: "Jaeger spans", Signal: SignalTraces, Requires: [][]string{
		{"traceID"}, {"spanID"}, {"startTimeMillis"}, {"operationName"}, {"duration"}}},
	{Name: "data-prepper", Title: "OpenTelemetry spans (Data Prepper)", Signal: SignalTraces, Requires: [][]string{
		{"traceId"}, {"spanId"}, {"startTime"}, {"durationInNanos"}}},
	{Name: "elastic-apm", Title: "Elastic APM spans", Signal: SignalTraces, Requires: [][]string{
		{"trace.id"}, {"span.id"}, {"@timestamp"}, {"span.duration.us"}}},
	{Name: "otel", Title: "OpenTelemetry spans", Signal: SignalTraces, Requires: [][]string{
		{"trace_id", "traceId"}, {"span_id", "spanId"}, {"@timestamp", "timestamp", "startTimeUnixNano", "startedAt"},
		{"duration", "duration_ms", "durationMs", "durationNano", "duration_nano", "durationNanos"}}},

	{Name: "kubernetes-flat", Title: "Kubernetes logs", Signal: SignalLogs, Requires: [][]string{
		{"@timestamp"}, {"message", "log"}, {"kubernetes_namespace_name"}}},
	{Name: "kubernetes", Title: "Kubernetes logs", Signal: SignalLogs, Requires: [][]string{
		{"@timestamp"}, {"message", "log"}, {"kubernetes.namespace_name"}}},
	{Name: "ecs", Title: "Elastic Common Schema logs", Signal: SignalLogs, Requires: [][]string{
		{"@timestamp"}, {"message"}, {"ecs.version", "log.level", "kubernetes.namespace"}}},
	{Name: "otel-logs", Title: "OpenTelemetry logs", Signal: SignalLogs, Requires: [][]string{
		{"body", "body.text"}, {"severityText", "severity_text", "severity.text"},
		{"@timestamp", "time", "observedTimestamp", "observedTime"}}},
	{Name: "logs", Title: "Logs", Signal: SignalLogs, Requires: [][]string{{"@timestamp"}, {"message"}}},
}

// DetectedFormat is one index family stored in a known format.
type DetectedFormat struct {
	Format string `json:"format"`
	Title  string `json:"title"`
	Signal string `json:"signal"`
	// Index is the name or pattern to query the whole family by.
	Index string `json:"index"`
	// Newest is the family's most recent index, which tells one still being
	// written from one left behind.
	Newest LatestIndex `json:"newest"`
	// Fields are the identifying fields the index maps, with their siblings.
	Fields FieldSet `json:"-"`
}

type FormatCatalog struct {
	Formats        []DetectedFormat `json:"formats"`
	Truncated      bool             `json:"truncated,omitempty"`
	TruncateReason string           `json:"truncateReason,omitempty"`
}

// DetectFormats reports the index families holding logs or traces in a known
// format, the most recently written first. It reads one small mapping per
// family. A family that cannot be read fails the detection only when none can.
func (i *Inspector) DetectFormats(ctx context.Context, request TargetRequest) (FormatCatalog, error) {
	targets, err := i.Targets(ctx, request)
	if err != nil {
		return FormatCatalog{}, err
	}
	catalog := FormatCatalog{Formats: []DetectedFormat{}, Truncated: targets.Truncated, TruncateReason: targets.TruncateReason}
	candidates := formatCandidates(targets.Targets)
	if len(candidates) > maxFormatCandidates {
		candidates = candidates[:maxFormatCandidates]
		catalog.Truncated = true
		catalog.TruncateReason = fmt.Sprintf("only the first %d index families were checked", maxFormatCandidates)
	}
	found := make([]*DetectedFormat, len(candidates))
	failures := make([]error, len(candidates))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(formatConcurrency)
	for index, target := range candidates {
		group.Go(func() error {
			found[index], failures[index] = i.detectFormat(groupCtx, target, request.Refresh)
			return nil
		})
	}
	_ = group.Wait()
	failed := 0
	for index := range candidates {
		if failures[index] != nil {
			failed++
		} else if found[index] != nil {
			catalog.Formats = append(catalog.Formats, *found[index])
		}
	}
	if failed > 0 {
		if failed == len(candidates) {
			return FormatCatalog{}, errors.Join(failures...)
		}
		catalog.Truncated = true
		catalog.TruncateReason = fmt.Sprintf("%d of %d index families could not be read: %v", failed, len(candidates), errors.Join(failures...))
	}
	slices.SortStableFunc(catalog.Formats, func(a, b DetectedFormat) int {
		if order := b.Newest.Created.Compare(a.Newest.Created); order != 0 {
			return order
		}
		return strings.Compare(a.Index, b.Index)
	})
	return catalog, nil
}

// formatCandidates is each index family once: a rotated index is covered by its
// group, a backing index by its data stream, and an alias by what it points at.
func formatCandidates(targets []Target) []Target {
	return slices.DeleteFunc(slices.Clone(targets), func(target Target) bool {
		return target.System || target.Hidden || strings.HasPrefix(target.Name, ".") || target.Kind == "alias" ||
			target.Kind == "index" && (target.Pattern != "" || target.DataStream != "")
	})
}

func (i *Inspector) detectFormat(ctx context.Context, target Target, refresh bool) (*DetectedFormat, error) {
	catalog, err := i.Fields(ctx, FieldRequest{Target: target, Names: formatFields, Refresh: refresh})
	if err != nil {
		return nil, err
	}
	fields := NewFieldSet(catalog.Fields)
	for _, format := range Formats {
		if !format.matches(fields) {
			continue
		}
		newest, err := i.newestIndex(ctx, target, refresh)
		if err != nil {
			return nil, err
		}
		return &DetectedFormat{
			Format: format.Name, Title: format.Title, Signal: format.Signal,
			Index: target.QueryName(), Newest: newest, Fields: fields,
		}, nil
	}
	return nil, nil
}

func (f Format) matches(fields FieldSet) bool {
	for _, alternatives := range f.Requires {
		if !slices.ContainsFunc(alternatives, func(name string) bool { _, ok := fields[name]; return ok }) {
			return false
		}
	}
	return true
}

// logFields are the fields a log view shows when an index has them.
var logFields = []string{
	"level", "log_level", "logtag", "stream", "service.name", "host.name",
	"kubernetes_container_name", "kubernetes_pod_name", "kubernetes.container_name", "kubernetes.pod_name",
	"kubernetes.container.name", "kubernetes.pod.name", "resource.attributes.service.name",
}

// formatFields is every field a detection asks an index about.
var formatFields = func() []string {
	names := slices.Clone(logFields)
	for _, format := range Formats {
		for _, alternatives := range format.Requires {
			names = append(names, alternatives...)
		}
	}
	return ExactFieldNames(names)
}()
