package query

import (
	"fmt"
	"iter"
	"time"

	rpchttp "github.com/flanksource/clicky/rpc/http"
	"github.com/flanksource/commons-db/context"
)

// walkBatchSize is how many rows one page of a full walk asks for. It is a
// transport detail rather than a cap a caller sees: a walk reads everything
// either way, and the batch only decides how often the backend is asked.
const walkBatchSize = DefaultMaxPageSize

// SupportsPaging reports which paging strategies the registered provider can
// serve natively. A provider with none is still pageable — the engine slices a
// buffered result for it — but only by running the whole query per page, which
// is why the distinction is worth being able to ask about.
func SupportsPaging(providerType string) PagingMode {
	provider, err := GetProvider(providerType)
	if err != nil {
		return 0
	}
	if paging, ok := provider.(PagingProvider); ok {
		return paging.PagingModes()
	}
	return PagingOffset
}

// PagesNatively reports whether this provider serves a page without producing
// the whole result first.
//
// SupportsPaging answers a different question — which strategies a caller may
// ask for — and answers PagingOffset for a provider that has no paging at all,
// because offset paging over a materialized result is still correct. Only this
// separates a walk that streams from one that buffers, which is what decides
// whether an all-row export can be served forward and what X-Export-Mode may
// truthfully call it.
func PagesNatively(providerType string) bool {
	provider, err := GetProvider(providerType)
	if err != nil {
		return false
	}
	_, ok := provider.(PagingProvider)
	return ok
}

// SupportsStreaming reports whether this provider can follow its source — tail a
// log, subscribe to an event feed — rather than answer one question and stop.
//
// It is the third question in this family and deliberately separate from the
// other two: paging walks a result set that already exists, and streaming waits
// for one that does not yet. A provider can do either, both or neither, and a
// surface offering a Follow control against a provider that cannot is offering a
// button that can only fail.
func SupportsStreaming(providerType string) bool {
	provider, err := GetProvider(providerType)
	if err != nil {
		return false
	}
	_, ok := provider.(StreamProvider)
	return ok
}

// walkRequest is the page a full forward walk asks for.
//
// It prefers a cursor wherever one is available: it is the only strategy that
// reads past a backend's offset ceiling, and the only one whose cost does not
// grow with how far it has already read. A provider that cannot cursor is
// walked by offset, which is correct and merely slower.
func walkRequest(p Profile, batch int) PageRequest {
	page := PageRequest{Limit: batch, ReadAll: true}
	// A derivation failure is not decided here: ExecutePages resolves the same
	// order and reports it. This only chooses a strategy, and offset is the
	// correct one for a profile that turns out to have no order at all.
	order, err := p.EffectiveOrder()
	if err == nil && len(order) > 0 && SupportsPaging(p.Provider.Type).Supports(PagingCursor) {
		page.Strategy = PagingCursor
	}
	return page
}

// ExecutePages resolves profile parameters and templates exactly like Execute,
// then yields the requested page and every page after it. Each raw provider
// page runs through page-capable processors before aliases, filters, columns,
// and styles. A processor that needs the whole result makes paging invalid.
//
// The sequence ends when the source is exhausted or the consumer stops ranging.
// A caller wanting a single page breaks after the first, which is also what
// releases the backend cursor.
func ExecutePages(ctx context.Context, p Profile, page PageRequest, params ...map[string]any) iter.Seq2[Page, error] {
	return executePages(ctx, pageExecution{Profile: p, Page: page, ApplyPipeline: true, Params: params})
}

func executeRawPages(ctx context.Context, p Profile, page PageRequest, params ...map[string]any) iter.Seq2[Page, error] {
	return executePages(ctx, pageExecution{Profile: p, Page: page, Params: params})
}

// pageExecution is one paged run of a profile. ApplyPipeline runs processors
// and row transforms over each raw page; Params holds at most one supplied map.
type pageExecution struct {
	Profile       Profile
	Page          PageRequest
	ApplyPipeline bool
	Params        []map[string]any
}

func validatePageExecution(run pageExecution) error {
	p := run.Profile
	if err := run.Page.Validate(); err != nil {
		return err
	}
	if err := p.Validate(); err != nil {
		return err
	}
	if p.Kind() == KindTrace {
		return fmt.Errorf("profile %q is a trace; use ExecuteStream", p.Name)
	}
	if !run.ApplyPipeline {
		return nil
	}
	label, err := nonPageProcessor(p.Processors)
	if err != nil {
		return profileError(p, err)
	}
	if label != "" {
		return fmt.Errorf("profile %q cannot be paged: processor %q needs the whole result", p.Name, label)
	}
	return nil
}

// resolvePageStrategy settles the strategy a cursor-only provider's first page
// implies and refuses a position or mode the profile and provider cannot serve.
func resolvePageStrategy(p Profile, page PageRequest, order Order) (PageRequest, error) {
	// A cursor-only provider's first page has no token yet, so without an
	// explicit strategy it looks like offset zero. Resolve that ambiguity here
	// rather than making every transport know which providers have no offset.
	modes := SupportsPaging(p.Provider.Type)
	if page.Strategy == 0 && page.Offset == 0 && page.Cursor.IsZero() &&
		!modes.Supports(PagingOffset) && modes.Supports(PagingCursor) {
		page.Strategy = PagingCursor
	}

	// A position past the first row only means something under a total order,
	// so the profile is held to declaring one before it can be asked for one.
	if page.Offset > 0 || !page.Cursor.IsZero() {
		if err := order.Pageable(); err != nil {
			return PageRequest{}, fmt.Errorf("profile %q cannot be paged: %w", p.Name, err)
		}
	}
	if mode := page.Mode(); !modes.Supports(mode) {
		return PageRequest{}, fmt.Errorf("profile %q: provider %q cannot page by %s (it serves %s)",
			p.Name, p.Provider.Type, mode, modes)
	}
	return page, nil
}

func executePages(ctx context.Context, run pageExecution) iter.Seq2[Page, error] {
	if err := validatePageExecution(run); err != nil {
		return ErrorPage(err)
	}
	p, applyPipeline := run.Profile, run.ApplyPipeline

	// Resolved once and used for both the provider request and the cursor scope
	// below: the scope is what a cursor is validated against, so serving a page
	// under one order and scoping it under another would stale every cursor the
	// walk mints.
	//
	// A sort the request names leads the declared order rather than replacing
	// it, so the tiebreaker paging depends on is still where it has to be. The
	// scope picks the resolved order up, which is what correctly stales a cursor
	// cut under a different sort.
	order, err := p.RequestedOrder(run.Page.Sort, run.Page.Desc)
	if err != nil {
		return ErrorPage(profileError(p, err))
	}
	page, err := resolvePageStrategy(p, run.Page, order)
	if err != nil {
		return ErrorPage(err)
	}

	if p.Namespace != "" {
		ctx = ctx.WithNamespace(p.Namespace)
	}
	var supplied map[string]any
	if len(run.Params) > 0 {
		supplied = run.Params[0]
	}
	// The first page of a walk picks the clock its date math resolves against and
	// stamps it into the cursor; every later page reads it back. Resolving afresh
	// per page would move a rolling window ("now-2d") between requests, which
	// changes the result set the cursor named — and, because the params are
	// fingerprinted, would stale every cursor this profile ever issued.
	now := time.Now()
	if pinned, ok := CursorWalkClock(page.Cursor); ok {
		now = pinned
	}
	resolved, filters, err := resolveProfileInput(ctx, p, supplied, now)
	if err != nil {
		return ErrorPage(profileError(p, err))
	}

	provider, err := GetProvider(p.Provider.Type)
	if err != nil {
		return ErrorPage(err)
	}
	req, err := buildProviderRequest(ctx, providerRequestInput{Provider: provider, Config: p.Provider, Query: p.Query, Search: p.Search, Spans: p.Spans, Defs: p.Params, Resolved: resolved})
	if err != nil {
		return ErrorPage(profileError(p, err))
	}
	req.Filters = filters
	req.RawRows = !applyPipeline || p.RenderMode() == RenderTraces
	req.Labels = p.Labels
	req.MetricMetadata = &MetricMetadata{}
	req.Order = order
	req.Diagnostics = page.Diagnostics
	req.Inspection = page.Inspection
	if req.Diagnostics == nil {
		req.Diagnostics = DiagnosticSink(ctx)
	}
	ctx, req, operation, err := prepareConnectionOperation(ctx, req)
	if err != nil {
		return ErrorPage(profileError(p, err))
	}
	scope := CursorScope{
		Labels:     p.Labels,
		Profile:    p.Name,
		Provider:   p.Provider.Type,
		Connection: req.Connection,
		Query:      req.Query,
		Search:     req.Search,
		Spans:      req.Spans,
		Options:    req.Options,
		Order:      order,
		Params:     resolved,
		Roles:      paramRoles(p.Params),
		Filters:    filters,
		Now:        now,
	}
	position, err := DecodeCursor(page.Cursor, scope)
	if err != nil {
		return ErrorPage(profileError(p, err))
	}
	if len(page.After) > 0 {
		if !page.Cursor.IsZero() || page.Offset != 0 {
			return ErrorPage(fmt.Errorf("After cannot combine with cursor or offset"))
		}
		if err := order.ValidatePosition(page.After); err != nil {
			return ErrorPage(err)
		}
		position.Keys = page.After
	}
	req.Position = position

	// The processors run on raw rows and before the cursor is minted: a page
	// they leave short is filled from the provider's next pages, and the cursor
	// resumes after the last one read — which is why the chain is assembled here
	// rather than wrapped around ExecutePages by the caller. A processor that
	// carries state across pages contributes it to the position too.
	rows := providerPages(ctx, p, req, page)
	if applyPipeline && len(p.Processors) > 0 {
		rows = ProcessPages(ctx, ProcessPagesRequest{Specs: p.Processors, Carried: position.State, Limit: page.Limit}, rows)
	}
	if applyPipeline {
		rows = withRowTransforms(ctx, p, rows)
	}
	return withConnectionLogging(operation, withCursors(scope, rows))
}

// withCursors mints each Page's Next from the keys its provider handed back.
// Providers deal in key values and never in the token format, so a cursor can
// only have been issued — and can only be validated — here.
func withCursors(scope CursorScope, pages iter.Seq2[Page, error]) iter.Seq2[Page, error] {
	return func(yield func(Page, error) bool) {
		for page, err := range pages {
			if err != nil {
				yield(Page{}, err)
				return
			}
			if len(page.NextKeys) > 0 {
				cursor, err := EncodeCursor(CursorEncoding{
					Scope: scope, Keys: page.NextKeys, PIT: page.PIT, Scroll: page.Scroll, State: page.State, Offset: page.NextOffset,
				})
				if err != nil {
					yield(Page{}, err)
					return
				}
				page.Next = cursor
			}
			if !yield(page, nil) {
				return
			}
		}
	}
}

// providerPages dispatches to a provider's native paging, or slices a buffered
// result for one that has none.
type requestPagingProvider interface {
	PagesForRequest(ctx context.Context, req ProviderRequest, page PageRequest) (iter.Seq2[Page, error], bool)
}

func providerPages(ctx context.Context, p Profile, req ProviderRequest, page PageRequest) iter.Seq2[Page, error] {
	provider, err := GetProvider(p.Provider.Type)
	if err != nil {
		return ErrorPage(err)
	}
	if paging, ok := provider.(requestPagingProvider); ok {
		if pages, supported := paging.PagesForRequest(ctx, req, page); supported {
			return withProviderTiming(ctx, pages)
		}
	}
	if paging, ok := provider.(PagingProvider); ok {
		return withProviderTiming(ctx, paging.Pages(ctx, req, page))
	}
	return withProviderTiming(ctx, func(yield func(Page, error) bool) {
		rows, err := provider.Execute(ctx, req)
		if err != nil {
			yield(Page{}, fmt.Errorf("profile %q: provider %q failed: %w", p.Name, p.Provider.Type, err))
			return
		}
		for pg, err := range bufferedPages(rows, page) {
			if req.MetricMetadata != nil && (len(req.MetricMetadata.Sources) > 0 || len(req.MetricMetadata.Notices) > 0) {
				pg.Metrics = req.MetricMetadata
			}
			if !yield(pg, err) {
				return
			}
		}
	})
}

// withProviderTiming attributes the time spent waiting on the provider for each
// page, and the rows it returned, to the request's Server-Timing "provider"
// phase. The clock restarts after each yield, so the consumer's own work on a
// page is never billed to the backend.
func withProviderTiming(ctx context.Context, pages iter.Seq2[Page, error]) iter.Seq2[Page, error] {
	return func(yield func(Page, error) bool) {
		started := time.Now()
		for page, err := range pages {
			rpchttp.AddTiming(ctx, rpchttp.TimingMetric{
				Name:     "provider",
				Duration: time.Since(started),
				Counters: []rpchttp.TimingCounter{{Name: "rows", Value: int64(len(page.Rows))}},
			})
			if !yield(page, err) {
				return
			}
			started = time.Now()
		}
	}
}

// bufferedPages serves pages out of an already-materialized result.
//
// It is correct and expensive in equal measure: the whole query ran to produce
// one page of it, and it runs again for the next. That cost is the reason
// PagingModes exists — a provider that can page natively says so, and this path
// is what remains for the ones that cannot.
func bufferedPages(rows []Row, page PageRequest) iter.Seq2[Page, error] {
	return func(yield func(Page, error) bool) {
		total := Total{Value: int64(len(rows)), Exact: true}
		for start := min(page.Offset, len(rows)); ; start += page.Limit {
			end := min(start+page.Limit, len(rows))
			if !yield(Page{
				Rows:    rows[start:end],
				HasMore: end < len(rows),
				Total:   &total,
			}, nil) {
				return
			}
			if end >= len(rows) {
				return
			}
		}
	}
}

// withRowTransforms applies the Profile's aliases, column projections and
// ignores to each batch as it passes, so a consumer that stops early never pays
// for rows it did not read.
func withRowTransforms(ctx context.Context, p Profile, pages iter.Seq2[Page, error]) iter.Seq2[Page, error] {
	return func(yield func(Page, error) bool) {
		index := 0
		for page, err := range pages {
			if err != nil {
				yield(Page{}, err)
				return
			}
			read := len(page.Rows)
			kept, styles, err := applyRowTransforms(ctx, p, page.Rows)
			if err != nil {
				yield(Page{}, fmt.Errorf("profile %q: rows %d-%d: %w", p.Name, index, index+read, err))
				return
			}
			page.Rows, page.Styles = kept, styles
			index += read
			if !yield(page, nil) {
				return
			}
		}
	}
}
