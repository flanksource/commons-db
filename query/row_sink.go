package query

import (
	gocontext "context"
	"errors"
	"fmt"
	"slices"

	"github.com/flanksource/commons-db/context"
)

// RowSink receives every row an execution reads, a page at a time, as it is
// read: a record store holding a result too large for memory, say. Execute
// hands each page to Write after the profile's processors and row transforms,
// and waits for it before asking the provider for the next, so a slow sink
// slows the read rather than buffering it.
type RowSink interface {
	// Open is called once, before the first page it receives, with the
	// profile's declared columns, so a sink can declare them even when no row
	// follows.
	Open(ctx gocontext.Context, columns []ColumnDef) error
	// Write receives one page of rows.
	Write(ctx gocontext.Context, rows []Row) error
	// Close is called once after the last page. truncated reports that the
	// provider stopped short of the source with a cap of its own, so what the
	// sink holds is not everything the query had.
	Close(ctx gocontext.Context, truncated bool) error
}

// RowSinkOptions decide when an execution records into its sink.
type RowSinkOptions struct {
	// Threshold is how many rows a result reaches before it is recorded. A
	// smaller result is returned as Result.Rows and the sink is never opened,
	// so it creates nothing; at the threshold the sink opens, the rows read so
	// far are flushed into it and every later page streams straight through.
	// 0 opens the sink before the first page; -1 never opens it.
	Threshold int
	// Limit, when positive, is the most rows the execution reads, held or
	// recorded: the walk stops there, before the threshold decides, and
	// Truncated says it cut the result. A Limit below the threshold keeps the
	// result as rows.
	Limit int
}

// NeverRecord is the Threshold that never opens the sink.
const NeverRecord = -1

type rowSinkKey struct{}

type attachedSink struct {
	sink    RowSink
	options RowSinkOptions
}

// WithRowSink returns a context whose next Execute records the rows it reads
// into sink once the result reaches options.Threshold. A recorded Result holds
// no rows — the sink holds every one of them, past the profile's
// MaxExportRows — only RowCount, Columns, Truncated and Recorded. A result
// that reaches MaxExportRows first is returned as those rows, truncated, and
// records nothing. A nil sink detaches one an outer context attached.
func WithRowSink(ctx context.Context, sink RowSink, options RowSinkOptions) context.Context {
	if sink == nil {
		return ctx.WithValue(rowSinkKey{}, nil)
	}
	return ctx.WithValue(rowSinkKey{}, &attachedSink{sink: sink, options: options})
}

// rowSinkFrom is the sink WithRowSink attached, or nil.
func rowSinkFrom(ctx context.Context) *attachedSink {
	attached, _ := ctx.Value(rowSinkKey{}).(*attachedSink)
	return attached
}

// validate refuses a threshold no execution can honour.
func (a *attachedSink) validate(p Profile) error {
	if threshold := a.options.Threshold; threshold < NeverRecord {
		return fmt.Errorf("profile %q: row sink threshold %d: use -1 never to record, 0 always to record, or a row count", p.Name, threshold)
	}
	if a.options.Limit < 0 {
		return fmt.Errorf("profile %q: row sink limit %d must not be negative", p.Name, a.options.Limit)
	}
	return validateSinkProfile(p)
}

// sinkDrain is one execution walking its pages toward a sink: buffered until
// the threshold, then recording. A result held as rows stops at the profile's
// maxExportRows like any read (drainPages); one recording has no ceiling.
type sinkDrain struct {
	p         Profile
	sink      RowSink
	threshold int
	limit     int
	maxRows   int
	opened    bool
	// full is set when continuing would exceed the active row limit.
	full    bool
	drained drainedPages
}

// drainToSink walks every page through the profile's page pipeline, keeping
// the rows while the result is smaller than the sink's threshold and
// recording all of them into the sink from the page that reaches it. The walk
// has no ceiling once recording: the sink, not memory, holds what it returns.
//
// A provider without Pages answers with its whole result, which the walk
// hands on a page at a time: such a provider holds its own result once, for
// as long as the walk lasts, and nothing past the threshold keeps it after.
func drainToSink(ctx context.Context, p Profile, req ProviderRequest, attached *attachedSink) (drainedPages, error) {
	if err := attached.validate(p); err != nil {
		return drainedPages{}, err
	}
	pageSize, limit := p.RowLimits().MaxPageSize, attached.options.Limit
	walk := walkRequest(p, pageSize)
	if limit > 0 {
		walk.Limit, walk.Ceiling = min(pageSize, limit), limit
	}
	pages := providerPages(ctx, p, req, walk)
	if len(p.Processors) > 0 {
		pages = ProcessPages(ctx, ProcessPagesRequest{Specs: p.Processors, Limit: pageSize}, pages)
	}
	pages = withRowTransforms(ctx, p, pages)
	drain := &sinkDrain{p: p, sink: attached.sink, threshold: attached.options.Threshold, limit: limit, maxRows: p.RowLimits().MaxExportRows}
	if drain.threshold == 0 {
		if err := drain.open(ctx); err != nil {
			return drainedPages{}, err
		}
	}
	for page, err := range pages {
		if err != nil {
			if !drain.opened {
				return drainedPages{}, err
			}
			drain.drained.Truncated = true
			return drain.drained, errors.Join(err, drain.sink.Close(gocontext.WithoutCancel(ctx), true))
		}
		if err := drain.add(ctx, page); err != nil {
			return drainedPages{}, err
		}
		if drain.full {
			break
		}
	}
	if !drain.opened {
		return drain.drained, nil
	}
	if err := drain.sink.Close(ctx, drain.drained.Truncated); err != nil {
		return drainedPages{}, fmt.Errorf("profile %q: close row sink: %w", p.Name, err)
	}
	return drain.drained, nil
}

// add takes one page: kept while the result is below the threshold, else
// written to the sink, opening it with the rows kept so far first.
func (d *sinkDrain) add(ctx context.Context, page Page) error {
	page = d.bound(page)
	d.drained.Truncated = d.drained.Truncated || page.Truncated
	d.drained.Warnings = append(d.drained.Warnings, page.Warnings...)
	d.drained.RowCount += int64(len(page.Rows))
	if d.drained.Columns == nil && len(page.Rows) > 0 {
		d.drained.Columns = recordedColumns(d.p, page.Rows[0])
	}
	reaches := d.opened || d.threshold > 0 && d.drained.RowCount >= int64(d.threshold)
	if len(page.Batches) > 0 && reaches {
		return fmt.Errorf("profile %q: query %q ran as a SQL program, whose result sets are read whole: a program returning %d or more rows cannot be recorded — make it a single SELECT, or keep its rows with a threshold of -1",
			d.p.Name, d.p.Query, d.threshold)
	}
	if !reaches {
		d.hold(page)
		return nil
	}
	if !d.opened {
		if err := d.open(ctx); err != nil {
			return err
		}
		if err := d.write(ctx, d.drained.Rows); err != nil {
			return err
		}
		d.drained.Rows, d.drained.Styles, d.drained.Batches = nil, nil, nil
	}
	return d.write(ctx, page.Rows)
}

// bound cuts page at the Limit, ending the walk there: Truncated when it cut
// rows or the source had more.
func (d *sinkDrain) bound(page Page) Page {
	if d.limit <= 0 {
		return page
	}
	room := d.limit - int(d.drained.RowCount)
	if len(page.Rows) < room || (len(page.Rows) == room && !page.HasMore) {
		return page
	}
	d.full = true
	page.Truncated = true
	page.Rows = page.Rows[:room]
	if len(page.Styles) > room {
		page.Styles = page.Styles[:room]
	}
	return page
}

// hold keeps a page of a result below the threshold, stopping at maxRows.
func (d *sinkDrain) hold(page Page) {
	d.drained.Rows = append(d.drained.Rows, page.Rows...)
	d.drained.Batches = append(d.drained.Batches, page.Batches...)
	if page.Styles != nil {
		d.drained.Styles = append(d.drained.Styles, page.Styles...)
	}
	if d.maxRows <= 0 || len(d.drained.Rows) < d.maxRows || len(d.drained.Rows) == d.maxRows && !page.HasMore {
		return
	}
	d.full = true
	d.drained.Truncated = true
	d.drained.Rows = d.drained.Rows[:d.maxRows]
	if len(d.drained.Styles) > d.maxRows {
		d.drained.Styles = d.drained.Styles[:d.maxRows]
	}
}

func (d *sinkDrain) open(ctx context.Context) error {
	if err := d.sink.Open(ctx, d.p.Columns); err != nil {
		return fmt.Errorf("profile %q: open row sink: %w", d.p.Name, err)
	}
	d.opened, d.drained.Recorded = true, true
	return nil
}

func (d *sinkDrain) write(ctx context.Context, rows []Row) error {
	if len(rows) == 0 {
		return nil
	}
	if err := d.sink.Write(ctx, rows); err != nil {
		return fmt.Errorf("profile %q: row sink: %w", d.p.Name, err)
	}
	return nil
}

// recordedColumns are the profile's declared column names, else the first
// row's keys sorted (a provider row carries no order of its own).
func recordedColumns(p Profile, first Row) []string {
	columns := make([]string, 0, max(len(p.Columns), len(first)))
	for _, column := range p.Columns {
		columns = append(columns, column.Name)
	}
	if len(columns) > 0 {
		return columns
	}
	for key := range first {
		columns = append(columns, key)
	}
	slices.Sort(columns)
	return columns
}

// validateSinkProfile refuses a profile whose pipeline needs the whole result
// before any row is final, which a sink written page by page cannot wait for.
func validateSinkProfile(p Profile) error {
	if p.Top != nil {
		return fmt.Errorf("profile %q streams its rows into a sink, which a top: (a sort over the whole result) cannot", p.Name)
	}
	label, err := nonPageProcessor(p.Processors)
	if err != nil {
		return profileError(p, err)
	}
	if label != "" {
		return fmt.Errorf("profile %q streams its rows into a sink, which processor %q cannot: it needs the whole result", p.Name, label)
	}
	return nil
}
