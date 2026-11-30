package providers

import (
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"strings"
	"time"

	dbconnection "github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/observability"
	"github.com/flanksource/commons-db/otel/span/layout"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
	"github.com/flanksource/commons-db/query/providers/internal/providerkit"
	opensearchgo "github.com/opensearch-project/opensearch-go/v2"
)

func init() {
	query.RegisterProvider(&opensearchProvider{})
}

// opensearchProvider runs a query against an OpenSearch index and returns one
// row per hit. HAR capture is maintained by the underlying searcher (feature
// "opensearch"). The connection is resolved from req.Connection; an inline
// address may be supplied via options.
type opensearchProvider struct{}

func (opensearchProvider) Type() string { return "opensearch" }

func (opensearchProvider) BackendCapabilities(
	_ context.Context,
	req query.ProviderRequest,
) (dbconnection.BackendCapabilities, error) {
	options, err := query.DecodeOptions[OpenSearchOptions](req.Options)
	if err != nil {
		return dbconnection.BackendCapabilities{}, err
	}
	return documentArrayCapabilities("opensearch", options.Index), nil
}

func documentArrayCapabilities(backend, database string) dbconnection.BackendCapabilities {
	return dbconnection.BackendCapabilities{
		Backend: backend, Database: database,
		Features: map[dbconnection.BackendCapability]dbconnection.BackendCapabilityStatus{
			dbconnection.BackendCapabilityArrayFilters: {
				Supported: true, Detail: "native multi-valued fields",
			},
		},
	}
}

type OpenSearchOptions struct {
	Layout *layout.Definition `json:"-"`
	OpenSearchPagingOptions
	// Address is an inline OpenSearch URL used when no stored connection is referenced.
	Address string `json:"address,omitempty"`

	// Index is the OpenSearch index to query.
	Index string `json:"index,omitempty"`

	// Limit is the maximum number of hits to return.
	Limit OpenSearchLimit `json:"limit,omitempty"`

	// Search is the structured search specification. It is mutually exclusive
	// with the profile's raw query.
	Search *esdsl.Search `json:"search,omitempty"`

	// TailPoll is how long a caught-up tail waits before asking the index
	// again. Empty is openSearchDefaultTailPoll. It has no effect on a query.
	TailPoll string `json:"tailPoll,omitempty"`

	// TailLag holds a tail's cursor that far behind now, so a document indexed
	// later than it was written still lands ahead of the cursor rather than
	// behind it. Empty is no lag: lines appear as soon as they are searchable,
	// and one that arrives late is never emitted. See openSearchTailBound.
	TailLag string `json:"tailLag,omitempty"`
}

// OpenSearchLimit is a hit limit as profiles and clients send it: the profile
// builder writes a string, while a hand-written profile or a browser query
// may carry a JSON number. Validate checks that either form is a count.
type OpenSearchLimit string

func (l *OpenSearchLimit) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		*l = OpenSearchLimit(text)
		return nil
	}
	var number json.Number
	if err := json.Unmarshal(data, &number); err != nil {
		return fmt.Errorf("opensearch limit must be a count, got %s", data)
	}
	*l = OpenSearchLimit(number)
	return nil
}

// Validate refuses a limit that is no count and a tail pacing that is no
// usable duration.
func (o OpenSearchOptions) Validate() error {
	if _, err := openSearchLimit(string(o.Limit)); err != nil {
		return err
	}
	_, err := openSearchTailOptions(o)
	return err
}

type openSearchPagingMode string

const (
	openSearchPagingScroll openSearchPagingMode = models.OpenSearchPagingModeScroll
	openSearchPagingPIT    openSearchPagingMode = models.OpenSearchPagingModePIT
)

type openSearchRuntime struct {
	threshold int
	searcher  *opensearch.Searcher
	// sampler is the client a walk's sampler reads the cluster with: set when
	// the run wants a server session, on a transport its diagnostics never
	// record. See openSearchSampler.
	sampler *opensearchgo.Client
	options OpenSearchOptions
	paging  openSearchPagingMode
}

// PagingModes reports both caller-facing strategies. Offset is served by
// from/size inside the index result window. Cursor paging uses the connection's
// configured OpenSearch backend cursor and works at any depth.
func (opensearchProvider) PagingModes() query.PagingMode {
	return query.PagingOffset | query.PagingCursor
}

// SupportsRequestSort reports yes: the order is rendered into the search body's
// own sort, and search_after keys are read back from it.
func (opensearchProvider) SupportsRequestSort() bool { return true }

// openSearchTiebreaker is the sort field that makes a derived order total.
//
// _id is unique per document and, being a document value, means the same thing
// in every search — so a position cut from one page resumes correctly in the
// next request without pinning anything. _shard_doc is OpenSearch's own
// tiebreaker and was the obvious candidate, but it is numbered inside a
// point-in-time: using it would oblige every page of every profile to open one,
// and a point-in-time over a dated wildcard pins a search context per shard —
// 55 of them for a fifty-day span, against a cluster default of 300. Paging
// would exhaust the cluster after a handful of views.
//
// It is only ever appended, never made the leading key. Sorting by _id alone
// forces a global fielddata sort that does not complete on a wide wildcard;
// behind a selective leading column it costs a fraction of a second.
const openSearchTiebreaker = "_id"

// NaturalOrder gives an unordered profile the order OpenSearch can page it by.
//
// The sort it is built on is the author's wherever there is one: the compiled
// search drops search.sort as soon as a profile order exists, so an order that
// ignored it would silently reorder a profile whose sort was deliberate. With
// no sort, the time field is the meaningful default for an index that declares
// one — newest first is what a span or log profile is read in. Either way the
// tiebreaker is appended, because a prefix of equal values is exactly where an
// untotalled order repeats or skips rows across a page boundary.
//
// A raw-DSL profile gets nothing. Its sort lives in hand-written JSON this
// package does not parse, and guessing an order for it would fight whatever the
// query already asked for.
func (opensearchProvider) NaturalOrder(config query.ProviderConfig) (query.Order, error) {
	opts, err := query.DecodeOptions[OpenSearchOptions](config.Options)
	if err != nil {
		return nil, err
	}
	return searchNaturalOrder(opts.Search), nil
}

// searchNaturalOrder is the order a structured search is read in, ending in the
// tiebreaker; nil when the search names no order. OpenSearch and OpenTelemetry
// share it because they send the same search body.
func searchNaturalOrder(search *esdsl.Search) query.Order {
	if search == nil {
		return nil
	}

	var order query.Order
	switch {
	case len(search.Sort) > 0:
		for _, by := range search.Sort {
			field := strings.TrimSpace(by.Field)
			// A sort the tiebreaker already covers, or one with no field to
			// name, would make the derived order invalid rather than total.
			if field == "" || field == openSearchTiebreaker {
				continue
			}
			order = append(order, query.OrderBy{
				Column: field,
				Desc:   strings.EqualFold(strings.TrimSpace(by.Order), "desc"),
			})
		}
	case strings.TrimSpace(search.TimeField) != "":
		order = append(order, query.OrderBy{Column: strings.TrimSpace(search.TimeField), Desc: true})
	default:
		// Neither a sort nor a time field means nothing here knows what order
		// this profile is meant to be read in. Paging by document position
		// alone would page correctly and present rows in an arbitrary sequence,
		// which is a worse answer than saying there is no order.
		return nil
	}

	if len(order) == 0 {
		return nil
	}
	return append(order, query.OrderBy{Column: openSearchTiebreaker, Unique: true})
}

func (p opensearchProvider) Execute(ctx context.Context, req query.ProviderRequest) ([]query.Row, error) {
	return drainOpenSearch(ctx, p, req)
}

// Pages walks the index with the connection's scroll or point-in-time cursor
// when requested, and by from/size otherwise. Both cursor backends keep one
// stable index view across the walk and release it after the last page.
func (p opensearchProvider) Pages(ctx context.Context, req query.ProviderRequest, page query.PageRequest) iter.Seq2[query.Page, error] {
	return func(yield func(query.Page, error) bool) {
		runtime, err := openSearchClient(ctx, req)
		if err != nil {
			yield(query.Page{}, err)
			return
		}
		var timeFieldMapping *esdsl.TimeFieldMapping
		if req.Search == nil && runtime.options.Search != nil {
			timeFieldMapping, err = ResolveOpenSearchTimeFieldMapping(ctx, OpenSearchTimeFieldMappingRequest{
				Searcher: runtime.searcher, Index: runtime.options.Index, Search: *runtime.options.Search,
				Params: openSearchParamBindings(req), Inspection: req.Inspection,
			})
			if err != nil {
				yield(query.Page{}, err)
				return
			}
		}
		walk := openSearchWalk{
			searcher:    runtime.searcher,
			index:       runtime.options.Index,
			paging:      runtime.paging,
			threshold:   runtime.threshold,
			diagnostics: req.Diagnostics,
			sampler:     runtime.sampler,
			build: func(position openSearchPage) (openSearchRequest, error) {
				return buildOpenSearchRequest(req, runtime.options, position, timeFieldMapping)
			},
			mapRows: func(raw opensearch.Response) ([]query.Row, error) {
				if req.RawRows || req.Search != nil {
					return attachSpanLayout(openSearchRows(raw), runtime.options.Layout)
				}
				return attachSpanLayout(logResultToRows(runtime.searcher.ParseResponse(ctx, raw)), runtime.options.Layout)
			},
		}
		walk.run(ctx, req, page, yield)
	}
}

// Stream tails the index by re-asking for the documents written past the last
// one it emitted.
//
// OpenSearch has no tail: its whole read surface is request/response, so unlike
// Loki's websocket or the kubelet's held-open read this is a poll, and the two
// consequences are worth naming because neither is visible in the rows.
//
// It opens no point-in-time. A PIT is what makes a cursor walk read one
// unchanging view of the index, and it is exactly wrong here — a frozen view
// cannot contain a document that did not exist when it was taken, which is the
// only kind of document a tail is waiting for.
//
// And a document is emitted only if it is indexed before the cursor passes its
// instant. Ingest is not instantaneous, so one buffered past that point is
// skipped and nothing here can tell: search_after moves forward and never looks
// back. options.tailLag holds the cursor behind now to leave room for it.
func (p opensearchProvider) Stream(ctx context.Context, req query.ProviderRequest, emit func(query.Row)) error {
	runtime, err := openSearchClient(ctx, req)
	if err != nil {
		return err
	}
	settings, err := openSearchTailOptions(runtime.options)
	if err != nil {
		return err
	}
	tailOrder, err := openSearchTailOrder(req, runtime.options)
	if err != nil {
		return err
	}
	// A cursor's keys are the sort values of the order that cut them, so keys
	// cut under the profile's order would resume a tail sorted differently at
	// whatever position those values happen to name — silently, and in the
	// wrong place.
	if len(req.Position.Keys) > 0 && tailOrder.Fingerprint() != req.Order.Fingerprint() {
		return fmt.Errorf(
			"this cursor was cut under %v but a tail follows %v, so it cannot resume from it",
			req.Order.Columns(), tailOrder.Columns())
	}

	var timeFieldMapping *esdsl.TimeFieldMapping
	if runtime.options.Search != nil {
		// Resolved once, before the first poll: the mapping carries the instant
		// the window's date math resolves against, so re-resolving it per poll
		// would slide the tail's lower bound forward under it.
		timeFieldMapping, err = ResolveOpenSearchTimeFieldMapping(ctx, OpenSearchTimeFieldMappingRequest{
			Searcher: runtime.searcher, Index: runtime.options.Index, Search: *runtime.options.Search,
			Params: openSearchParamBindings(req), Inspection: req.Inspection,
		})
		if err != nil {
			return err
		}
	}
	// Checked now so a lag that cannot be bounded fails the start; each poll
	// then bounds again from its own now, so the cursor keeps moving.
	if _, _, err := openSearchTailBound(runtime.options.Search, settings.lag, timeFieldMapping, time.Now().UTC()); err != nil {
		return err
	}

	// The tail reads in its own ascending order rather than the profile's — see
	// openSearchTailOrder — and the request is what carries that to the sort.
	tailReq := req
	tailReq.Order = tailOrder

	walk := openSearchWalk{
		searcher:    runtime.searcher,
		index:       runtime.options.Index,
		paging:      runtime.paging,
		diagnostics: req.Diagnostics,
		build: func(position openSearchPage) (openSearchRequest, error) {
			built, err := buildOpenSearchRequest(tailReq, runtime.options, position, timeFieldMapping)
			if err != nil {
				return openSearchRequest{}, err
			}
			boundField, boundValue, err := openSearchTailBound(runtime.options.Search, settings.lag, timeFieldMapping, time.Now().UTC())
			if err != nil {
				return openSearchRequest{}, err
			}
			applyOpenSearchTailBound(built.body, boundField, boundValue)
			return built, nil
		},
		mapRows: func(raw opensearch.Response) ([]query.Row, error) {
			return logResultToRows(runtime.searcher.ParseResponse(ctx, raw)), nil
		},
	}
	return walk.tail(ctx, tailReq, settings, emit)
}

func openSearchClient(ctx context.Context, req query.ProviderRequest) (openSearchRuntime, error) {
	opts, err := providerkit.DecodeOptions[OpenSearchOptions](req.Options)
	if err != nil {
		return openSearchRuntime{}, err
	}

	address, err := providerkit.ResolveInlineURL(ctx, opts.Address, "opensearch")
	if err != nil {
		return openSearchRuntime{}, err
	}
	backend := opensearch.Backend{Address: address}
	var pagingConnection *models.Connection
	configuredLayout := ""
	var transport http.RoundTripper
	if req.Connection != "" {
		conn, err := ctx.HydrateConnectionByURL(req.Connection)
		if err != nil {
			return openSearchRuntime{}, fmt.Errorf("could not hydrate connection[%s]: %w", req.Connection, err)
		}
		if conn == nil {
			return openSearchRuntime{}, fmt.Errorf("connection[%s] not found", req.Connection)
		}
		pagingConnection = conn
		if opts.Index == "" {
			opts.Index = conn.Properties["index"]
		}
		configuredLayout = conn.Properties["span_layout"]
		if backend.Address == "" {
			backend.Address = conn.URL
		}
		backend.InspectionKey = fmt.Sprintf("%s:connection:%s:%d", ctx.ConnectionCacheScope(), conn.ID, conn.UpdatedAt.UnixNano())
		httpConnection, err := dbconnection.NewHTTPConnection(ctx, *conn)
		if err != nil {
			return openSearchRuntime{}, err
		}
		transport = httpConnection.Transport()
	}
	if backend.Address == "" {
		return openSearchRuntime{}, fmt.Errorf("opensearch address is required")
	}
	transport = observability.ApplyHTTPObservability(ctx, "opensearch", transport, nil)

	// A debug run watches the wire as well as the body: which URL the search
	// went to and which headers the connection put on it are half of "where did
	// these rows come from", and neither is anywhere in the profile.
	policy, err := resolveOpenSearchPagingPolicy(pagingConnection, opts.OpenSearchPagingOptions)
	if err != nil {
		return openSearchRuntime{}, err
	}
	searcher, err := opensearch.NewWithTransport(ctx, backend, nil, req.Diagnostics.HTTPTransport(transport))
	if err != nil {
		return openSearchRuntime{}, err
	}
	sampler, err := openSearchSampler(ctx, req, backend, transport)
	if err != nil {
		return openSearchRuntime{}, err
	}
	opts.Layout, err = resolveSpanLayout(ctx, searcher, opts.Index, req, configuredLayout)
	if err != nil {
		return openSearchRuntime{}, err
	}
	return openSearchRuntime{searcher: searcher, sampler: sampler, options: opts, paging: policy.mode, threshold: policy.threshold}, nil
}

func openSearchClientForConnection(ctx context.Context, conn *models.Connection) (openSearchRuntime, error) {
	if conn == nil || conn.URL == "" {
		return openSearchRuntime{}, fmt.Errorf("OpenSearch connection URL is required")
	}
	policy, err := resolveOpenSearchPagingPolicy(conn, OpenSearchPagingOptions{})
	if err != nil {
		return openSearchRuntime{}, err
	}
	httpConnection, err := dbconnection.NewHTTPConnection(ctx, *conn)
	if err != nil {
		return openSearchRuntime{}, err
	}
	transport := observability.ApplyHTTPObservability(ctx, "opensearch", httpConnection.Transport(), nil)
	searcher, err := opensearch.NewWithTransport(ctx, opensearch.Backend{
		Address: conn.URL, InspectionKey: fmt.Sprintf("%s:connection:%s:%d", ctx.ConnectionCacheScope(), conn.ID, conn.UpdatedAt.UnixNano()),
	}, nil, transport)
	if err != nil {
		return openSearchRuntime{}, err
	}
	// Nothing wraps this searcher's transport in diagnostics, so its own client
	// is one a sampler can read through without being recorded.
	return openSearchRuntime{searcher: searcher, sampler: searcher.GetRawClient(), paging: policy.mode, threshold: policy.threshold}, nil
}

func resolveOpenSearchPagingMode(conn *models.Connection) (openSearchPagingMode, error) {
	value := ""
	if conn != nil {
		value = strings.ToLower(strings.TrimSpace(conn.Properties[models.OpenSearchPropertyPagingMode]))
	}
	switch value {
	case "", models.OpenSearchPagingModeScroll:
		return openSearchPagingScroll, nil
	case models.OpenSearchPagingModePIT:
		return openSearchPagingPIT, nil
	default:
		return "", fmt.Errorf("invalid OpenSearch paging mode %q; expected %q or %q",
			value, models.OpenSearchPagingModeScroll, models.OpenSearchPagingModePIT)
	}
}
