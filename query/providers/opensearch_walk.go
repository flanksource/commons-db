package providers

import (
	stdcontext "context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	opensearchgo "github.com/opensearch-project/opensearch-go/v2"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/query"
)

// openSearchWalk pages an OpenSearch index. Both the log provider and the trace
// provider read the same index the same way and differ only in how they shape a
// hit into a row, so the walk is shared and the shaping is injected.
type openSearchWalk struct {
	searcher  *opensearch.Searcher
	index     string
	paging    openSearchPagingMode
	threshold int

	// diagnostics is non-nil only for a debug run, and records the search this
	// walk actually issues — the body with every runtime filter and time range
	// already folded in, which is the query no view of the profile can show.
	diagnostics *query.ProviderDiagnostics

	// sampler reads the cluster for a walk whose run wants a session, on a
	// client the diagnostics never record. opaqueID and progress are set by
	// startSession for such a walk: the X-Opaque-Id every page carries, and how
	// far it has read.
	sampler  *opensearchgo.Client
	opaqueID string
	progress *openSearchProgress

	// build renders the search body for one position.
	build func(openSearchPage) (openSearchRequest, error)

	// mapRows shapes a response's hits into rows, one row per hit and in hit
	// order.
	mapRows func(opensearch.Response) ([]query.Row, error)
}

// drainOpenSearch reads every row of an index-backed provider into one slice.
//
// It prefers a cursor wherever the profile declares an order, for the same
// reason the engine's own full walk does: search_after is the only strategy
// that reads past the index result window, and a read of everything that
// stopped there would be a read of the first 10,000 rows reported as a failure
// — which is what a caller asking for all of an index used to get. An
// unordered profile has no position to resume from and is walked by from/size,
// so it is still held to the window and still says so.
func drainOpenSearch(ctx context.Context, provider query.PagingProvider, req query.ProviderRequest) ([]query.Row, error) {
	page := query.PageRequest{Limit: openSearchWalkBatch, ReadAll: true}
	if len(req.Order) > 0 {
		page.Strategy = query.PagingCursor
	}
	var result []query.Row
	for current, err := range provider.Pages(ctx, req, page) {
		if err != nil {
			return nil, err
		}
		result = append(result, current.Rows...)
	}
	return result, nil
}

// run walks the index, sampling the cluster beside it when the run wants a
// server session.
func (w openSearchWalk) run(
	ctx context.Context,
	req query.ProviderRequest,
	page query.PageRequest,
	yield func(query.Page, error) bool,
) {
	w, stop, err := w.startSession(ctx)
	if err != nil {
		yield(query.Page{}, err)
		return
	}
	defer stop()
	w.walk(ctx, req, page, yield)
}

// walk chooses the backend once from the read budget, or resumes the mechanism
// recorded by the previous page.
func (w openSearchWalk) walk(
	ctx context.Context,
	req query.ProviderRequest,
	page query.PageRequest,
	yield func(query.Page, error) bool,
) {
	if page.ReadAll {
		built, err := w.build(openSearchPage{})
		if err != nil {
			yield(query.Page{}, err)
			return
		}
		if built.limit > 0 && (page.Ceiling == 0 || built.limit < page.Ceiling) {
			page.Ceiling = built.limit
		}
		if page.Ceiling > 0 {
			yield = boundedOpenSearchYield(page.Ceiling, yield)
		}
	}
	if page.Mode() == query.PagingCursor && len(req.Order) == 0 {
		yield(query.Page{}, fmt.Errorf("this profile declares no order, so a cursor has nothing to resume after; declare `order:` ending in a unique column"))
		return
	}
	if req.Position.Offset > 0 {
		page.Offset = req.Position.Offset
		w.byOffset(ctx, req, page, yield)
		return
	}
	stateful := req.Position.Scroll != "" || req.Position.PIT != ""
	if !stateful && len(req.Position.Keys) > 0 {
		w.byKeys(ctx, req, page, "", yield)
		return
	}
	if stateful || page.Offset == 0 && (openSearchPagingPolicy{mode: w.paging, threshold: w.threshold}).usesCursor(page) {
		if req.Position.PIT != "" && w.paging != openSearchPagingPIT {
			yield(query.Page{}, fmt.Errorf(
				"this cursor uses point-in-time paging, but the connection is configured for scroll paging; restart the walk without the cursor"))
			return
		}
		if req.Position.Scroll != "" && w.paging != openSearchPagingScroll {
			yield(query.Page{}, fmt.Errorf(
				"this cursor uses scroll paging, but the connection is configured for point-in-time paging; restart the walk without the cursor"))
			return
		}
		if w.paging == openSearchPagingPIT {
			w.byPIT(ctx, req, page, yield)
			return
		}
		w.byScroll(ctx, req, page, yield)
		return
	}
	w.byOffset(ctx, req, page, yield)
}

// byScroll serves cursor pages from OpenSearch's scroll API. Scroll is the
// default backend cursor because it reads the same documents as an ordinary
// index search while keeping one stable search context across the whole walk.
func (w openSearchWalk) byScroll(
	ctx context.Context,
	req query.ProviderRequest,
	page query.PageRequest,
	yield func(query.Page, error) bool,
) {
	scrollID := req.Position.Scroll
	releaseScroll := false
	defer func() {
		if !releaseScroll || scrollID == "" {
			return
		}
		cleanup, cancel := context.NewContext(stdcontext.WithoutCancel(ctx.Context)).WithTimeout(10 * time.Second)
		defer cancel()
		if err := w.searcher.ClearScroll(cleanup, scrollID); err != nil {
			ctx.Warnf("failed to clear opensearch scroll: %v", err)
		}
	}()

	for {
		hits, err := w.scroll(ctx, page.Limit, scrollID)
		if scrollID == "" && w.readsWithoutSnapshot(ctx, req, err) {
			w.byKeys(ctx, req, page, "", yield)
			return
		}
		if err != nil {
			releaseScroll = true
			yield(query.Page{}, err)
			return
		}
		if hits.raw.ScrollID != "" {
			scrollID = hits.raw.ScrollID
		}
		current := query.Page{
			Rows: hits.rows, Total: openSearchTotal(hits.raw), Truncated: hits.capped, Scroll: scrollID,
		}
		current.HasMore = hits.full() && scrollID != ""
		if current.HasMore {
			keys, err := openSearchSortKeys(hits.raw, req.Order)
			if err != nil {
				releaseScroll = true
				yield(query.Page{}, err)
				return
			}
			current.NextKeys = keys
		}
		releaseScroll = !current.HasMore
		if !yield(current, nil) {
			releaseScroll = page.ReadAll || releaseScroll
			return
		}
		if !current.HasMore {
			return
		}
	}
}

func (w openSearchWalk) scroll(
	ctx context.Context,
	pageSize int,
	scrollID string,
) (openSearchHits, error) {
	// Built on every page, a resumed scroll included: the size the scroll was
	// opened with is the request's, and a profile's own size can hold it below
	// pageSize, which is what a full page is measured against.
	built, err := w.build(openSearchPage{size: pageSize})
	if err != nil {
		return openSearchHits{}, err
	}
	if scrollID != "" {
		details := map[string]any{"index": w.index, "limit": built.limitParam(), "paging": "scroll", "scroll": scrollID}
		w.diagnostics.RecordRequest("", nil, details)
		started := time.Now()
		raw, err := w.searcher.ScrollNext(ctx, opensearch.ScrollPageRequest{ID: scrollID, OpaqueID: w.opaqueID})
		return w.finishScroll(started, raw, built, err)
	}
	body, err := built.encode()
	if err != nil {
		return openSearchHits{}, err
	}
	details := map[string]any{"index": w.index, "limit": built.limitParam(), "paging": "scroll"}
	details["pagingThreshold"] = w.threshold
	w.diagnostics.RecordRequest(body, nil, details)
	started := time.Now()
	raw, err := w.searcher.OpenScroll(ctx, opensearch.ScrollRequest{
		Request: opensearch.Request{Index: w.index, Query: body, Limit: built.limitParam(), OpaqueID: w.opaqueID},
	})
	return w.finishScroll(started, raw, built, err)
}

func (w openSearchWalk) finishScroll(
	started time.Time,
	raw opensearch.Response,
	built openSearchRequest,
	err error,
) (openSearchHits, error) {
	details := map[string]any{"index": w.index, "paging": "scroll"}
	if err != nil {
		w.diagnostics.RecordError(err)
		w.diagnostics.RecordResponse(started, 0, details)
		return openSearchHits{}, err
	}
	rows, err := w.mapRows(raw)
	if err != nil {
		return openSearchHits{}, err
	}
	if w.diagnostics.WantsPreview() {
		w.diagnostics.RecordPreview("application/json", query.MarshalDiagnosticPreview(raw))
	}
	w.diagnostics.RecordResponse(started, len(rows), map[string]any{
		"index": w.index, "paging": "scroll", "took": raw.Took, "timedOut": raw.TimedOut,
		"total": raw.Hits.Total.Value, "relation": raw.Hits.Total.Relation,
	})
	w.progress.record(raw, len(rows))
	if len(rows) != len(raw.Hits.Hits) {
		return openSearchHits{}, fmt.Errorf(
			"opensearch returned %d hits but mapped to %d rows; their positions no longer line up",
			len(raw.Hits.Hits), len(rows))
	}
	return openSearchHits{raw: raw, rows: rows, size: built.limit, capped: built.capped}, nil
}

// openSearchHits is one response mapped to rows, beside the hit cap the request
// actually sent. A profile's own size can hold that cap below the page asked
// for; the page is still full, and the walk goes on, when it fills the cap.
type openSearchHits struct {
	raw    opensearch.Response
	rows   []query.Row
	size   int
	capped bool
}

func (h openSearchHits) full() bool { return h.size > 0 && len(h.rows) == h.size }

// byOffset serves from/size pages, bounded by the index result window.
//
// Its continuation carries the next offset and stays stateless. Reads beyond
// the result window must start a new complete read using a cursor.
func (w openSearchWalk) byOffset(
	ctx context.Context,
	req query.ProviderRequest,
	page query.PageRequest,
	yield func(query.Page, error) bool,
) {
	// The next page starts after the rows this one read, not a page.Limit
	// later: a page the profile's size capped holds fewer.
	for from := page.Offset; ; {
		if from+page.Limit > openSearchResultWindow {
			yield(query.Page{}, fmt.Errorf(
				"reading past row %d needs a cursor: OpenSearch refuses a from/size search beyond the index result window (%d); follow the cursor this profile returns with each page, or declare `order:` ending in a unique column so it can return one",
				openSearchResultWindow, openSearchResultWindow))
			return
		}
		hits, err := w.search(ctx, openSearchPage{from: from, size: page.Limit})
		if err != nil {
			yield(query.Page{}, err)
			return
		}
		current := query.Page{
			Rows:      hits.rows,
			HasMore:   hits.full() && openSearchHasMore(hits.raw, from+len(hits.rows)),
			Total:     openSearchTotal(hits.raw),
			Truncated: hits.capped,
		}
		if current.HasMore && len(req.Order) > 0 && len(hits.rows) > 0 {
			keys, err := openSearchSortKeys(hits.raw, req.Order)
			if err != nil {
				yield(query.Page{}, err)
				return
			}
			current.NextKeys = keys
			current.NextOffset = from + len(hits.rows)
		}
		if !yield(current, nil) || !current.HasMore {
			return
		}
		from += len(hits.rows)
	}
}

// openSearchSortKeys reads the position of a response's last hit, which is what
// the next page resumes after.
func openSearchSortKeys(raw opensearch.Response, order query.Order) ([]any, error) {
	last := raw.Hits.Hits[len(raw.Hits.Hits)-1]
	if len(last.Sort) != len(order) {
		return nil, fmt.Errorf(
			"opensearch returned %d sort values for a %d column order; a cursor cut from them would resume in the wrong place",
			len(last.Sort), len(order))
	}
	// A page ending on a document with no entry for a nested sort would hand
	// search_after a null key for that sort. Whether OpenSearch resumes past it
	// among the documents missing the entry is unverified, so the cursor is
	// refused rather than risk a walk that silently repeats or skips them.
	for index, by := range order {
		if by.Nested != "" && last.Sort[index] == nil {
			return nil, fmt.Errorf(
				"cannot page past a document with no %q entry in %s, which the order sorts by; narrow the result to documents carrying it, or page without a cursor",
				strings.Join(slices.Sorted(maps.Values(by.Where)), ","), by.Nested)
		}
	}
	return last.Sort, nil
}

// readsWithoutSnapshot reports whether a walk goes on by its sort keys because
// err says the cluster has no room for the snapshot it asked for. Without an
// order there are no keys to go on by, so the refusal stands.
func (w openSearchWalk) readsWithoutSnapshot(ctx context.Context, req query.ProviderRequest, err error) bool {
	var refused *opensearch.SnapshotRefusedError
	if !errors.As(err, &refused) || len(req.Order) == 0 {
		return false
	}
	ctx.Debugf("reading %s by sort keys, without a snapshot: %v", w.index, err)
	return true
}

// byPIT serves pages over a point-in-time, so every page of one walk reads the
// same view of the index.
func (w openSearchWalk) byPIT(
	ctx context.Context,
	req query.ProviderRequest,
	page query.PageRequest,
	yield func(query.Page, error) bool,
) {
	pit := req.Position.PIT
	if pit == "" {
		opened, err := w.searcher.OpenPIT(ctx, w.index, opensearch.DefaultPITKeepAlive)
		if err != nil && !w.readsWithoutSnapshot(ctx, req, err) {
			yield(query.Page{}, err)
			return
		}
		pit = opened
	}
	w.byKeys(ctx, req, page, pit, yield)
}

// byKeys serves search_after pages, over the point-in-time pit or, when it is
// empty, over the live index. A live walk holds nothing in the cluster and
// still never repeats a row, because the order is unique; it can miss one
// indexed behind the position it has reached.
func (w openSearchWalk) byKeys(
	ctx context.Context,
	req query.ProviderRequest,
	page query.PageRequest,
	pit string,
	yield func(query.Page, error) bool,
) {
	releasePIT := false
	defer func() {
		if releasePIT && pit != "" {
			cleanup, cancel := context.NewContext(stdcontext.WithoutCancel(ctx.Context)).WithTimeout(10 * time.Second)
			defer cancel()
			if err := w.searcher.ClosePIT(cleanup, pit); err != nil {
				ctx.Warnf("failed to close opensearch point-in-time: %v", err)
			}
		}
	}()

	after := req.Position.Keys
	for {
		hits, err := w.search(ctx, openSearchPage{size: page.Limit, after: after, pit: pit})
		if err == nil && pit == "" {
			err = hits.raw.Complete()
		}
		if err != nil {
			releasePIT = true
			yield(query.Page{}, err)
			return
		}

		current := query.Page{
			Rows:      hits.rows,
			Total:     openSearchTotal(hits.raw),
			Truncated: hits.capped,
			PIT:       pit,
		}
		if len(hits.rows) > 0 {
			keys, err := openSearchSortKeys(hits.raw, req.Order)
			if err != nil {
				yield(query.Page{}, err)
				return
			}
			after = keys
			current.HasMore = hits.full()
			if current.HasMore {
				current.NextKeys = keys
			}
		}
		releasePIT = !current.HasMore
		if !yield(current, nil) {
			releasePIT = page.ReadAll || releasePIT
			return
		}
		if !current.HasMore {
			return
		}
	}
}

// search issues one search and maps its hits, keeping the raw response beside
// the rows so the sort values and the total survive the mapping.
func (w openSearchWalk) search(ctx context.Context, position openSearchPage) (openSearchHits, error) {
	built, err := w.build(position)
	if err != nil {
		return openSearchHits{}, err
	}
	body, err := built.encode()
	if err != nil {
		return openSearchHits{}, err
	}
	index := w.index
	if position.pit != "" {
		// A point-in-time already names the indices it was opened over.
		index = ""
	}
	details := openSearchDiagnosticDetails(w.index, built.limitParam(), position)
	details["pagingThreshold"] = w.threshold
	details["paging"] = "offset"
	if position.pit != "" {
		details["paging"] = "pit"
	}
	w.diagnostics.RecordRequest(body, nil, details)
	started := time.Now()
	search := opensearch.Request{
		Index:    index,
		Query:    body,
		Limit:    built.limitParam(),
		PIT:      position.pit,
		OpaqueID: w.opaqueID,
	}
	raw, err := w.searcher.SearchRaw(ctx, search)
	if err != nil {
		w.diagnostics.RecordError(err)
		w.diagnostics.RecordResponse(started, 0, details)
		return openSearchHits{}, openSearchFailure(err, search)
	}
	if position.size > 0 && len(raw.Hits.Hits) > position.size {
		raw.Hits.Hits = raw.Hits.Hits[:position.size]
		built.capped = true
	}
	rows, err := w.mapRows(raw)
	if err != nil {
		return openSearchHits{}, err
	}
	if w.diagnostics.WantsPreview() {
		w.diagnostics.RecordPreview("application/json", query.MarshalDiagnosticPreview(raw))
	}
	w.diagnostics.RecordResponse(started, len(rows), map[string]any{
		"index": w.index, "took": raw.Took, "timedOut": raw.TimedOut,
		"total": raw.Hits.Total.Value, "relation": raw.Hits.Total.Relation,
	})
	w.progress.record(raw, len(rows))

	// A cursor is cut from the raw hits by position, so a mapping that dropped
	// or reordered one would resume the walk somewhere other than where it
	// stopped — silently, and only for the rows that went missing.
	if len(rows) != len(raw.Hits.Hits) {
		return openSearchHits{}, fmt.Errorf(
			"opensearch returned %d hits but mapped to %d rows; their positions no longer line up",
			len(raw.Hits.Hits), len(rows))
	}
	return openSearchHits{raw: raw, rows: rows, size: built.limit, capped: built.capped}, nil
}

// openSearchDiagnosticDetails says which slice of the index a recorded search
// asked for. The body alone does not: from and search_after are written into it
// by the walk, and size never reaches it at all.
func openSearchDiagnosticDetails(index, limit string, position openSearchPage) map[string]any {
	details := map[string]any{"index": index, "limit": limit}
	if position.from > 0 {
		details["from"] = position.from
	}
	if len(position.after) > 0 {
		details["searchAfter"] = position.after
	}
	if position.pit != "" {
		details["pit"] = position.pit
	}
	return details
}

// openSearchFailure attaches the search that failed to the error. OpenSearch
// answers a rejected query with a parse exception and a Java stack trace that
// names neither the index nor any part of the DSL it refused, so the request is
// the only thing that makes the message actionable.
func openSearchFailure(err error, search opensearch.Request) error {
	details := map[string]any{"index": search.Index, "limit": search.Limit}
	if search.PIT != "" {
		details["pit"] = search.PIT
	}
	diagnostics := query.NewDiagnostics(query.DiagnosticOptions{Provider: "opensearch", Query: search.Query, Detail: query.DiagnosticFull})
	diagnostics.RecordRequest(search.Query, nil, details)
	return query.WithDiagnostics(err, diagnostics)
}

// openSearchTotal reads the hit count, carrying whether the index could state
// it exactly — past track_total_hits it reports a lower bound, and a caller
// shown that as a total would read "10000" where the truth is "at least 10000".
func openSearchTotal(raw opensearch.Response) *query.Total {
	if raw.Hits.Total.Value == 0 && raw.Hits.Total.Relation == "" {
		return nil
	}
	return &query.Total{
		Value: raw.Hits.Total.Value,
		Exact: raw.Hits.Total.Relation == "eq",
	}
}

// openSearchHasMore reports whether the index holds rows past the ones read so
// far. An inexact total cannot rule more out, so it does not.
func openSearchHasMore(raw opensearch.Response, read int) bool {
	total := openSearchTotal(raw)
	if total == nil || !total.Exact {
		return true
	}
	return int64(read) < total.Value
}
