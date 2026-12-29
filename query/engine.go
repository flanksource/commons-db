package query

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/clicky/api"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query/esdsl"
)

// Row is a single result record keyed by column name. It is a type alias for
// the generic map so provider code (ported from duty/dataquery) and CEL
// evaluation can treat rows uniformly.
type Row = map[string]any

// RowPresenter restores a typed record's table presentation after a provider
// has returned it as a generic Row. It is used only for the interactive Clicky
// document; raw exports keep the provider values unchanged.
type RowPresenter interface {
	Columns() []api.ColumnDef
	Present(Row) (map[string]any, error)
}

// Result is the output of executing a Profile: the tabular rows plus any named
// context objects (Policy/Plan/Integrations side panels, each
// produced by a SubQuery).
type Result struct {
	Metrics *MetricMetadata `json:"metrics,omitempty" yaml:"metrics,omitempty"`
	// Profile is the name of the Profile that produced this Result.
	Profile string `json:"profile,omitempty" yaml:"profile,omitempty"`

	// Rows are the primary tabular records.
	Rows []Row `json:"rows" yaml:"rows"`

	// Presenter supplies rich cells for the interactive table without changing
	// the raw values serialized by JSON, CSV, Excel, and other exports.
	Presenter RowPresenter `json:"-" yaml:"-"`

	// Context holds named side objects keyed by SubQuery name.
	Context map[string]any `json:"context,omitempty" yaml:"context,omitempty"`

	// ColumnFilterKeys binds rendered columns to native server filter params.
	ColumnFilterKeys map[string]string `json:"-" yaml:"-"`

	// ColumnSortKeys binds rendered columns to the public name a request sorts
	// them by. A column absent from it cannot be ordered on, which is what makes
	// the table render its header inert rather than offering a sort the server
	// would refuse.
	ColumnSortKeys map[string]string `json:"-" yaml:"-"`

	// Styles holds each row's evaluated ColumnDef.Style classes, keyed by column
	// name and positionally parallel to Rows. It is render-only and deliberately
	// off the wire: styling a cell must not change the value an export carries.
	Styles []map[string]string `json:"-" yaml:"-"`

	// Truncated reports that this result is short of what the query had to
	// give — the Profile's export ceiling stopping the read, or the backend
	// applying a cap of its own. It travels with the Result so a partial answer
	// is never mistaken for a complete one.
	Truncated bool `json:"truncated,omitempty" yaml:"truncated,omitempty"`

	// Warnings are what the source says its rows leave out.
	Warnings []Warning `json:"warnings,omitempty" yaml:"warnings,omitempty"`

	// Batches are what each batch of a SQL program returned, in order, when the
	// query ran as a program rather than as a pageable query (see BatchResult).
	// Rows then holds the last result set with columns.
	Batches []BatchResult `json:"batches,omitempty" yaml:"batches,omitempty"`

	// Recorded reports that the execution recorded its rows into the row sink
	// WithRowSink attached, the result having reached the sink's threshold:
	// Rows is then empty, and RowCount and Columns are what the sink holds.
	Recorded bool     `json:"recorded,omitempty" yaml:"recorded,omitempty"`
	RowCount int64    `json:"rowCount,omitempty" yaml:"rowCount,omitempty"`
	Columns  []string `json:"columns,omitempty" yaml:"columns,omitempty"`
}

// Execute runs a Profile end-to-end: resolve the supplied params, render the
// query, dispatch to the provider, run processors, and then evaluate aliases,
// filters, columns, and styles. Context SubQueries are available to processors.
//
// params carries the server-side filter values for the Profile's declared Params
// (omit when there are none). They are validated/coerced against the
// declarations and exposed to the query template as `params`.
//
// The read stops at the Profile's own MaxExportRows, and Result.Truncated says
// whether stopping there left rows behind. Every buffered caller — the CLI, a
// replay, a reconcile that cannot merge — is asking for the whole result, and
// "the whole result" against an unbounded source is not a number any of them
// can hold. The ceiling is the profile's to raise.
func Execute(ctx context.Context, p Profile, params ...map[string]any) (*Result, error) {
	var supplied map[string]any
	if len(params) > 0 {
		supplied = params[0]
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if p.Kind() == KindTrace {
		return nil, fmt.Errorf("profile %q is a trace; use ExecuteStream", p.Name)
	}
	if p.Namespace != "" {
		ctx = ctx.WithNamespace(p.Namespace)
	}
	resolved, filters, err := resolveProfileInput(ctx, p, supplied, time.Now())
	if err != nil {
		return nil, profileError(p, err)
	}
	return executeResolved(ctx, p, resolved, filters)
}

// executeResolved runs the post-param pipeline: render → provider → context
// sub-queries → processors → row mapping (→ top sort/limit). Shared by Execute
// and each top-session tick.
func executeResolved(ctx context.Context, p Profile, resolved map[string]any, filters []ColumnFilterValue) (*Result, error) {
	ctx = withProfileFrame(ctx, p.Name)
	provider, err := GetProvider(p.Provider.Type)
	if err != nil {
		return nil, err
	}
	req, err := buildProviderRequest(ctx, providerRequestInput{Provider: provider, Config: p.Provider, Query: p.Query, Search: p.Search, Spans: p.Spans, Defs: p.Params, Resolved: resolved})
	if err != nil {
		return nil, profileError(p, err)
	}
	req.RawRows = p.RenderMode() == RenderTraces
	req.Filters = filters
	req.Labels = p.Labels
	req.MetricMetadata = &MetricMetadata{}
	req.Order, err = p.EffectiveOrder()
	if err != nil {
		return nil, profileError(p, err)
	}
	req.Diagnostics = DiagnosticSink(ctx)
	ctx, req, operation, err := prepareConnectionOperation(ctx, req)
	if err != nil {
		return nil, profileError(p, err)
	}

	// The sink is this execution's alone: a profile the provider reads in turn
	// (a nested profile, a context sub-query) must not write into it.
	attached := rowSinkFrom(ctx)
	ctx = WithRowSink(ctx, nil, RowSinkOptions{})
	sinking := attached != nil && attached.options.Threshold != NeverRecord
	var drained drainedPages
	if sinking {
		drained, err = drainToSink(ctx, p, req, attached)
	} else {
		drained, err = drainPages(ctx, p, req)
	}
	operation.Finish(max(len(drained.Rows), int(drained.RowCount)), err)
	if err != nil && !drained.Recorded {
		return nil, err
	}

	result := &Result{Profile: p.Name, Rows: drained.Rows, Truncated: drained.Truncated, Warnings: drained.Warnings, Batches: drained.Batches, Styles: drained.Styles}
	if drained.Recorded {
		result.Recorded, result.RowCount, result.Columns = true, drained.RowCount, drained.Columns
		if result.Columns == nil {
			result.Columns = recordedColumns(p, nil)
		}
	}
	if err != nil {
		return result, err
	}
	if len(req.MetricMetadata.Sources) > 0 || len(req.MetricMetadata.Notices) > 0 {
		result.Metrics = req.MetricMetadata
	}

	for name, sub := range p.Context {
		subRows, err := executeSubQuery(ctx, sub, p.Params, resolved)
		if err != nil {
			return nil, fmt.Errorf("profile %q: context %q failed: %w", p.Name, name, err)
		}
		if result.Context == nil {
			result.Context = map[string]any{}
		}
		result.Context[name] = subRows
	}

	// A sink's pages already ran through the processors and row transforms.
	if !sinking {
		result, err = applyProcessors(ctx, p.Processors, result)
		if err != nil {
			return nil, profileError(p, err)
		}
		result.Rows, result.Styles, err = applyRowTransforms(ctx, p, result.Rows)
		if err != nil {
			return nil, profileError(p, err)
		}
	}
	result.Warnings = drained.Warnings
	if p.Top != nil {
		var cut bool
		result.Rows, cut = sortAndLimit(result.Rows, p.Top.SortBy, p.Top.Limit)
		result.Truncated = result.Truncated || cut
	}
	result.ColumnFilterKeys, err = p.ColumnFilterKeys()
	if err != nil {
		return nil, profileError(p, err)
	}
	result.ColumnSortKeys, err = p.ColumnSortKeys()
	if err != nil {
		return nil, profileError(p, err)
	}
	return result, nil
}

// sortAndLimit orders rows descending by the named column, then truncates to
// limit. Zero values leave the rows untouched. The second return reports that
// the cut actually removed rows, so a snapshot that dropped the tail is not
// presented as the whole of it.
func sortAndLimit(rows []Row, sortBy string, limit int) ([]Row, bool) {
	if sortBy != "" {
		sort.SliceStable(rows, func(i, j int) bool {
			return compareRowValues(rows[i][sortBy], rows[j][sortBy]) > 0
		})
	}
	if limit > 0 && len(rows) > limit {
		return rows[:limit], true
	}
	return rows, false
}

// drainPages walks every page of the provider's result, stopping at the
// Profile's export ceiling.
//
// truncated reports that the walk did not see all the query had. Two separate
// things cause that and both matter: the ceiling cutting the read, and the
// provider applying a cap of its own. The second is the one that used to be
// invisible — a backend default quietly limiting a read is otherwise
// indistinguishable from a small table, which is how "read everything" came to
// mean "read the first 500 and say nothing".
func drainPages(ctx context.Context, p Profile, req ProviderRequest) (drainedPages, error) {
	maxRows := p.RowLimits().MaxExportRows
	batch := walkBatchSize
	if maxRows > 0 && maxRows < batch {
		batch = maxRows
	}
	walk := walkRequest(p, batch)
	walk.Ceiling = maxRows

	var drained drainedPages
	for page, err := range providerPages(ctx, p, req, walk) {
		if err != nil {
			return drainedPages{}, err
		}
		drained.Truncated = drained.Truncated || page.Truncated
		drained.Warnings = append(drained.Warnings, page.Warnings...)
		drained.Rows = append(drained.Rows, page.Rows...)
		drained.Batches = append(drained.Batches, page.Batches...)
		// At an exact fit, keep reading any terminal provider error.
		if maxRows > 0 && (len(drained.Rows) > maxRows || len(drained.Rows) == maxRows && page.HasMore) {
			drained.Truncated = true
			drained.Rows = drained.Rows[:maxRows]
			break
		}
	}
	return drained, nil
}

// drainedPages is everything a full walk read: the rows, whether the walk
// stopped short of the source, and the batches of a SQL program.
type drainedPages struct {
	Rows      []Row
	Truncated bool
	Warnings  []Warning
	Batches   []BatchResult
	// Styles are the kept rows' styles, set only by a walk that already ran
	// the row transforms (drainToSink).
	Styles []map[string]string
	// Recorded reports that drainToSink recorded the rows into its sink, which
	// leaves Rows empty; RowCount and Columns are then what it recorded.
	Recorded bool
	RowCount int64
	Columns  []string
}

// compareRowValues orders numbers numerically and everything else by its
// string form.
func compareRowValues(a, b any) int {
	af, aok := toFloat(a)
	bf, bok := toFloat(b)
	if aok && bok {
		switch {
		case af < bf:
			return -1
		case af > bf:
			return 1
		default:
			return 0
		}
	}
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case float32:
		return float64(n), true
	case float64:
		return n, true
	case string:
		// SQL drivers surface numeric/decimal columns as strings.
		f, err := strconv.ParseFloat(n, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

// executeSubQuery runs a context sub-query against the parent profile's already
// resolved params, which carry the parent's declarations with them.
func executeSubQuery(ctx context.Context, sub SubQuery, defs []ParamDef, params map[string]any) ([]Row, error) {
	provider, err := GetProvider(sub.Provider.Type)
	if err != nil {
		return nil, err
	}
	req, err := buildProviderRequest(ctx, providerRequestInput{Provider: provider, Config: sub.Provider, Query: sub.Query, Defs: defs, Resolved: params})
	if err != nil {
		return nil, err
	}
	ctx, req, operation, err := prepareConnectionOperation(ctx, req)
	if err != nil {
		return nil, err
	}
	rows, err := provider.Execute(ctx, req)
	operation.Finish(len(rows), err)
	return rows, err
}

// buildProviderRequest resolves the query, provider options and connection
// against the profile params. Providers with structural query binding receive
// values separately from their query text. Callers set Filters, Order and
// Position on the result.
type providerRequestInput struct {
	Search   *esdsl.Search
	Spans    SpanMappings
	Provider Provider
	Config   ProviderConfig
	Query    string
	Defs     []ParamDef
	Resolved map[string]any
}

func buildProviderRequest(ctx context.Context, in providerRequestInput) (ProviderRequest, error) {
	provider, cfg, rawQuery, defs, resolved := in.Provider, in.Config, in.Query, in.Defs, in.Resolved
	templateParams, err := providerTemplateParams(cfg, defs, resolved)
	if err != nil {
		return ProviderRequest{}, err
	}
	template := newParamTemplate(ctx, templateParams)
	var logical *esdsl.Search
	if in.Search != nil {
		encoded, err := json.Marshal(in.Search)
		if err != nil {
			return ProviderRequest{}, err
		}
		var searchOptions map[string]any
		if err := json.Unmarshal(encoded, &searchOptions); err != nil {
			return ProviderRequest{}, err
		}
		rendered, err := template.renderOptions(searchOptions)
		if err != nil {
			return ProviderRequest{}, err
		}
		encoded, err = json.Marshal(rendered)
		if err != nil {
			return ProviderRequest{}, err
		}
		logical = &esdsl.Search{}
		if err := json.Unmarshal(encoded, logical); err != nil {
			return ProviderRequest{}, err
		}
	}
	options, err := template.renderOptions(cfg.Options)
	if err != nil {
		return ProviderRequest{}, err
	}
	var queryText string
	var queryArgs []any
	var queryIdentifiers []string
	parameterizer, parameterized := provider.(QueryParameterizer)
	if selector, ok := provider.(QueryParameterizationSelector); ok {
		resolvedConfig := cfg
		resolvedConfig.Options = options
		parameterized = parameterized && selector.ParameterizesQuery(resolvedConfig)
	}
	if parameterized {
		var parameterized ParameterizedQuery
		parameterized, err = parameterizer.ParameterizeQuery(QueryParameterizationRequest{
			Query: rawQuery, Params: templateParams, Definitions: defs,
		})
		if err != nil {
			return ProviderRequest{}, fmt.Errorf("query: %w", err)
		}
		queryText = parameterized.Query
		queryArgs = parameterized.Args
		queryIdentifiers = parameterized.Identifiers
		for _, name := range parameterized.UsedParams {
			template.used[name] = true
		}
	} else {
		queryText, err = template.render("query", rawQuery)
		if err != nil {
			return ProviderRequest{}, err
		}
	}
	connection, err := template.render("provider.connection", cfg.Connection)
	if err != nil {
		return ProviderRequest{}, err
	}
	if connection == "" {
		if connection, err = ctx.DefaultConnection(cfg.Type); err != nil {
			return ProviderRequest{}, fmt.Errorf("default %s connection: %w", cfg.Type, err)
		}
	}
	return ProviderRequest{
		Search:           logical,
		Spans:            in.Spans,
		Provider:         cfg.Type,
		Connection:       connection,
		Query:            queryText,
		QueryArgs:        queryArgs,
		QueryIdentifiers: queryIdentifiers,
		Options:          options,
		Params:           resolved,
		ParamRoles:       paramRoles(defs),
		TemplatedParams:  template.usedParams(),
	}, nil
}
