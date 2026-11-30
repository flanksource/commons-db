// Package recordresults serves record streams through the profile engine: one
// read-only `sql` profile per result type, over the sqlite index a
// recordstore.Indexer keeps caught up, addressed by a stream param.
//
// One profile per type rather than per stream is the point. Every profile is a
// catalog entry, an OpenAPI path and a sidebar item, so a profile per stream
// would grow all three with every capture; a stream param grows none of them.
// Paging, column filters, filter value lookups, sort and export are the
// engine's own, applied to the index by SQL.
package recordresults

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/flanksource/clicky/api"
	"github.com/flanksource/commons-db/db/sqlitetable"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/datetime"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/sqlite"
)

// MaxExportRows is where an all-row export of a result stops. It is well above
// the engine default because a capture is read whole far more often than a
// table is: a trace of a busy run is tens of thousands of rows.
const MaxExportRows = 1_000_000

const (
	streamParam    = "stream"
	afterSeqParam  = "afterSeq"
	toSeqParam     = "toSeq"
	fromParam      = "from"
	toParam        = "to"
	rootsOnlyParam = "rootsOnly"
	seqColumn      = "seq"
	streamIDKey    = "stream_id"
)

var segmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// RegistryOptions configure a Registry.
type RegistryOptions struct {
	// Prefix names every result profile <prefix>/<kind>, and namespaces the
	// index connection.
	Prefix string

	// Schemas is the kind catalog Index resolves kinds through.
	// RegisterResultType fills it.
	Schemas *recordstore.Schemas

	// Index is the sqlite file result profiles read. It must have been opened
	// with Schemas.Kind as its schema.
	Index *sqlite.Backend

	// Source is the authoritative backend result streams are written to. The
	// registry constructs the Indexer that mirrors it into Index, so preparation
	// and profile reads cannot accidentally name different indexes. A result
	// type that follows its streams (ResultType.Follow) needs a
	// *recordstore.Notifier here, which captures must append through.
	Source recordstore.Backend

	// ConnectionName names the index's virtual connection,
	// connection://<prefix>/<name>.
	ConnectionName string

	// OnQuery observes a validated result query after its read lease ends.
	// It receives the absolute path of the SQLite index serving the query.
	OnQuery func(context.Context, string)
}

// ResultType declares one kind of record a stream holds, and the profile that
// serves it.
type ResultType[T any] struct {
	// Kind is the stream kind, and the last segment of the profile name.
	Kind string

	// Title is the human name of the result type.
	Title string

	// TimeColumn, when set, names T's datetime column: it becomes the table's
	// timestamp, the rows are ordered newest first, and the profile takes a
	// from/to time window over it in place of the column's own filter. Without
	// it rows are in seq order and there is no time window.
	TimeColumn string

	// DefaultFrom is where the time window starts when a request names no
	// from — date math such as now-12h, or RFC3339. Empty leaves the window
	// open, so a request with no from reads the whole stream. It needs a
	// TimeColumn.
	DefaultFrom string

	// KeyColumn, when set, names T's string column identifying a row within a
	// stream: a stream holds each key once, and OnConflict says what appending
	// a row whose key it already holds does (recordstore.KindOptions.Key).
	KeyColumn string

	// Retention says how long a stream of the type keeps its rows
	// (recordstore.KindOptions.Retention).
	Retention recordstore.Retention

	// OnConflict says whether appending a row whose key the stream holds skips
	// it or replaces the stored row (recordstore.KindOptions.OnConflict).
	// Replacing needs KeyColumn and a sqlite store.
	OnConflict recordstore.OnConflict

	// Dynamic makes the type's streams add a column for every key their rows
	// bring beyond T's own, typed by the first value
	// (recordstore.KindOptions.Dynamic), and its profile serve those columns
	// too once they exist. MaxDynamicColumns caps them; zero is 256.
	Dynamic           bool
	MaxDynamicColumns int

	// Enrich, when set, adds EnrichColumns to the rows the type's profile
	// serves as they are read — pages, follows and exports alike. The columns
	// are computed, so nothing filters or sorts by them; the rows the enricher
	// is given must come back one for one with their stored columns intact.
	Enrich        Enricher
	EnrichColumns []query.ColumnDef

	// Compact lists the rules by which a sqlite store drops rows from the
	// middle of the type's streams as it sweeps (recordstore.KindOptions.Compact).
	// A rule with OlderThan needs TimeColumn.
	Compact []recordstore.CompactRule

	// Indexes declares indexes over T's columns beyond the one TimeColumn
	// brings (recordstore.KindOptions.Indexes). Once created, an index is
	// never dropped.
	Indexes []recordstore.IndexDef

	// Compressed names T's large text or JSON columns to store compressed in
	// sqlite (recordstore.KindOptions.Compressed): read back whole, never
	// filtered, searched or indexed by.
	Compressed []string

	// Follow lets a session tail the type's streams: its profile reads through
	// the ProviderType provider, which streams each appended row, rather than
	// plain sqlite. Only a type whose rows each stand alone should follow — one
	// listed as the latest row per id would stream superseded rows.
	Follow bool

	// SearchColumns, when set, names T's text columns (string or JSON) a
	// search matches: the profile takes a search-role param q, and keeps the
	// rows where any of them contains its text, ignoring case.
	SearchColumns []string

	// Hierarchy identifies an invocation and its caller for root-only reads.
	Hierarchy *HierarchyColumns

	// Views are SQL profiles over the type's streams, each served as
	// <prefix>/<kind>/<view>. They read the index exactly as the type's own
	// profile does, but never follow, search or read roots only.
	Views []ResultView
}

// HierarchyColumns names the stored relationship used by a root-only read.
type HierarchyColumns struct {
	ID     string
	Parent string
}

// RegisteredResultType is one registered result type as a caller finds it.
type RegisteredResultType struct {
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Profile string `json:"profile"`

	// Streams is the profile reading several streams of the type at once,
	// merged: the streams param lists them.
	Streams string `json:"streams"`

	Views []RegisteredResultView `json:"views,omitempty"`
}

// Registry is the result types a server serves: a profilestore.VirtualStore of
// their profiles, the resolver of the index connection those profiles read,
// and the BeforeExecute hook that catches the index up first.
type Registry struct {
	prefix     string
	schemas    *recordstore.Schemas
	index      *sqlite.Backend
	indexer    *recordstore.Indexer
	notifier   *recordstore.Notifier
	connection models.Connection
	onQuery    func(context.Context, string)

	// router is the source when it routes per call: each route's streams are
	// indexed under <route>:<stream>.
	router *recordstore.Router

	mu          sync.RWMutex
	results     map[string]registeredResult
	enrichments map[string]enrichment

	// recordMu serialises RecordKind, so two sinks recording one kind at once
	// register it once. catalogKinds makes List and a miss of Get serve every
	// kind the catalog records (OpenOptions.RecordedKinds).
	recordMu     sync.Mutex
	catalogKinds bool
}

type registeredResult struct {
	RegisteredResultType
	profile query.Profile

	// registration and tableColumns are a dynamic type's own, to rebuild its
	// profile once its table has more columns than the profile was built over.
	registration *registration
	tableColumns int

	// view marks one of the type's views, which refuses baseOnly: the params
	// of the type's own profile it does not share.
	view     bool
	baseOnly []string

	// streams marks the type's profile reading the streams param's streams.
	streams bool
}

// NewRegistry validates options and returns an empty registry.
func NewRegistry(options RegistryOptions) (*Registry, error) {
	switch {
	case !segmentPattern.MatchString(options.Prefix):
		return nil, fmt.Errorf("result registry prefix %q must be one path segment of letters, digits, . _ -", options.Prefix)
	case options.Schemas == nil:
		return nil, fmt.Errorf("result registry: kind schemas are required")
	case options.Index == nil:
		return nil, fmt.Errorf("result registry: a sqlite index is required")
	case options.Source == nil:
		return nil, fmt.Errorf("result registry: a record source is required")
	case !segmentPattern.MatchString(options.ConnectionName):
		return nil, fmt.Errorf("result registry connection name %q must be one segment of letters, digits, . _ -", options.ConnectionName)
	}
	source := options.Source
	notifier, notifies := source.(*recordstore.Notifier)
	if notifies {
		source = notifier.Unwrap()
	}
	indexer, err := recordstore.NewIndexer(source, options.Index)
	if err != nil {
		return nil, fmt.Errorf("result registry: %w", err)
	}
	now := time.Now()
	router, _ := source.(*recordstore.Router)
	registry := &Registry{
		prefix: options.Prefix, schemas: options.Schemas, index: options.Index, indexer: indexer, notifier: notifier, router: router,
		onQuery: options.OnQuery,
		connection: models.Connection{
			ID: uuid.New(), Name: options.ConnectionName, Namespace: options.Prefix, Source: "recordstore",
			Type: models.ConnectionTypeSQLite, URL: options.Index.ReadDSN(), Virtual: true, ReadOnly: true,
			CreatedAt: now, UpdatedAt: now,
		},
		results: map[string]registeredResult{}, enrichments: map[string]enrichment{},
	}
	followRegistries.add(registry)
	return registry, nil
}

// RegisterResultType declares T's kind: its columns (reflected through
// query.ColumnsFor) become the kind's schema and index table, and a profile
// <prefix>/<kind> serves its streams.
func RegisterResultType[T any](registry *Registry, resultType ResultType[T]) error {
	if resultType.Title == "" {
		return fmt.Errorf("result type %q needs a title", resultType.Kind)
	}
	schema, err := resultType.KindSchema()
	if err != nil {
		return err
	}
	columns := schema.Columns
	if err := validateDefaultFrom(resultType.TimeColumn, resultType.DefaultFrom); err != nil {
		return fmt.Errorf("result type %q: %w", resultType.Kind, err)
	}
	if err := validateEnrichment(columns, resultType.Enrich, resultType.EnrichColumns); err != nil {
		return fmt.Errorf("result type %q: %w", resultType.Kind, err)
	}
	if err := validateSearchColumns(columns, resultType.SearchColumns, resultType.Compressed); err != nil {
		return fmt.Errorf("result type %q: %w", resultType.Kind, err)
	}
	if err := validateHierarchy(columns, resultType.KeyColumn, resultType.Hierarchy); err != nil {
		return fmt.Errorf("result type %q: %w", resultType.Kind, err)
	}
	for _, column := range columns {
		if column.Name == seqColumn || column.Name == streamIDKey {
			return fmt.Errorf("result type %q declares %q, which every stream table reserves", resultType.Kind, column.Name)
		}
	}
	presenter, err := newTypedRowPresenter[T]()
	if err != nil {
		return fmt.Errorf("result type %q: %w", resultType.Kind, err)
	}
	return registry.register(registration{
		result: RegisteredResultType{
			Kind: resultType.Kind, Title: resultType.Title, Profile: registry.prefix + "/" + resultType.Kind,
		},
		columns:       columns,
		options:       schema.Options,
		timeColumn:    resultType.TimeColumn,
		defaultFrom:   resultType.DefaultFrom,
		presenter:     presenter,
		follow:        resultType.Follow,
		enrich:        resultType.Enrich,
		enrichColumns: resultType.EnrichColumns,
		searchColumns: resultType.SearchColumns,
		hierarchy:     resultType.Hierarchy,
		views:         resultType.Views,
	})
}

// KindSchema is the record-store schema of T's kind: T's columns (reflected
// through query.ColumnsFor, the time column marked as the timestamp) and the
// kind options the type declares, validated as the store would.
func (resultType ResultType[T]) KindSchema() (recordstore.KindSchema, error) {
	if err := recordstore.ValidateKind(resultType.Kind); err != nil {
		return recordstore.KindSchema{}, err
	}
	columns, err := query.ColumnsFor(reflect.TypeFor[T]())
	if err != nil {
		return recordstore.KindSchema{}, fmt.Errorf("result type %q: %w", resultType.Kind, err)
	}
	if err := markTimeColumn(columns, resultType.TimeColumn); err != nil {
		return recordstore.KindSchema{}, fmt.Errorf("result type %q: %w", resultType.Kind, err)
	}
	schema := recordstore.KindSchema{
		Kind: resultType.Kind, Columns: columns,
		Options: recordstore.KindOptions{
			Key: resultType.KeyColumn, Retention: resultType.Retention, OnConflict: resultType.OnConflict,
			TimeColumn: resultType.TimeColumn, Dynamic: resultType.Dynamic, MaxDynamicColumns: resultType.MaxDynamicColumns,
			Compressed: resultType.Compressed, Compact: resultType.Compact, Indexes: resultType.Indexes,
		},
	}
	if err := schema.Validate(); err != nil {
		return recordstore.KindSchema{}, fmt.Errorf("result type %q: %w", resultType.Kind, err)
	}
	return schema, nil
}

// validateDefaultFrom refuses a default window start the profile could never
// resolve, at registration rather than on the first read.
func validateDefaultFrom(timeColumn, defaultFrom string) error {
	if defaultFrom == "" {
		return nil
	}
	if timeColumn == "" {
		return fmt.Errorf("DefaultFrom %q needs a TimeColumn to bound", defaultFrom)
	}
	if _, err := datetime.Parse(defaultFrom, time.Now()); err != nil {
		return fmt.Errorf("DefaultFrom %q is neither date math nor RFC3339: %w", defaultFrom, err)
	}
	return nil
}

type typedRowPresenter[T any] struct {
	columns []api.ColumnDef
}

func newTypedRowPresenter[T any]() (query.RowPresenter, error) {
	typeOfT := reflect.TypeFor[T]()
	tableProviderType := reflect.TypeFor[api.TableProvider]()
	if typeOfT.Kind() == reflect.Interface {
		return nil, nil
	}
	var value reflect.Value
	switch {
	case typeOfT.Implements(tableProviderType):
		if typeOfT.Kind() == reflect.Pointer {
			value = reflect.New(typeOfT.Elem())
		} else {
			value = reflect.New(typeOfT).Elem()
		}
	case reflect.PointerTo(typeOfT).Implements(tableProviderType):
		value = reflect.New(typeOfT)
	default:
		return nil, nil
	}
	provider, ok := value.Interface().(api.TableProvider)
	if !ok {
		return nil, fmt.Errorf("%s declares TableProvider but cannot be instantiated", typeOfT)
	}
	declared, err := query.ColumnsFor(typeOfT)
	if err != nil {
		return nil, err
	}
	if err := query.ValidateTableColumns(provider.Columns(), declared); err != nil {
		return nil, err
	}
	columns := append([]api.ColumnDef{api.Column(seqColumn).Label("Seq").DefaultHidden().Build()}, provider.Columns()...)
	return typedRowPresenter[T]{columns: columns}, nil
}

func (p typedRowPresenter[T]) Columns() []api.ColumnDef { return slices.Clone(p.columns) }

func (typedRowPresenter[T]) Present(row query.Row) (map[string]any, error) {
	encoded, err := json.Marshal(row)
	if err != nil {
		return nil, fmt.Errorf("encode indexed row: %w", err)
	}
	var value T
	if err := json.Unmarshal(encoded, &value); err != nil {
		return nil, fmt.Errorf("decode indexed row as %s: %w", reflect.TypeFor[T](), err)
	}
	provider, ok := any(value).(api.TableProvider)
	if !ok {
		provider, ok = any(&value).(api.TableProvider)
	}
	if !ok {
		return nil, fmt.Errorf("decoded %s does not implement TableProvider", reflect.TypeFor[T]())
	}
	values := provider.Row()
	if values == nil {
		return nil, fmt.Errorf("%s TableProvider returned a nil row", reflect.TypeFor[T]())
	}
	presented := maps.Clone(map[string]any(row))
	for key, value := range values {
		presented[key] = value
	}
	presented[seqColumn] = row[seqColumn]
	return presented, nil
}

func (typedRowPresenter[T]) Detail(row query.Row) (api.Textable, error) {
	encoded, err := json.Marshal(row)
	if err != nil {
		return nil, err
	}
	var value T
	if err := json.Unmarshal(encoded, &value); err != nil {
		return nil, err
	}
	if provider, ok := any(value).(api.DetailProvider); ok {
		return provider.RowDetail(), nil
	}
	if provider, ok := any(&value).(api.DetailProvider); ok {
		return provider.RowDetail(), nil
	}
	return nil, nil
}

func markTimeColumn(columns []query.ColumnDef, name string) error {
	if name == "" {
		return nil
	}
	index := slices.IndexFunc(columns, func(column query.ColumnDef) bool { return column.Name == name })
	if index < 0 {
		return fmt.Errorf("time column %q is not one of its columns", name)
	}
	if !columns[index].Type.IsTime() {
		return fmt.Errorf("time column %q is %s, not a datetime", name, columns[index].Type)
	}
	columns[index].Kind = query.ColumnKindTimestamp
	return nil
}

// registration is one result type as RegisterResultType resolved it.
type registration struct {
	result      RegisteredResultType
	columns     []query.ColumnDef
	options     recordstore.KindOptions
	timeColumn  string
	defaultFrom string
	presenter   query.RowPresenter
	follow      bool

	enrich        Enricher
	enrichColumns []query.ColumnDef

	searchColumns []string
	hierarchy     *HierarchyColumns
	views         []ResultView

	// recorded marks a kind RecordKind declared rather than a result type.
	recorded bool
}

func (r *Registry) register(registration registration) error {
	result := registration.result
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.results[result.Profile]; exists {
		return fmt.Errorf("result type %q is already registered", result.Kind)
	}
	if registration.follow && r.notifier == nil {
		return fmt.Errorf("result type %q follows its streams, which needs the registry's Source to be a *recordstore.Notifier", result.Kind)
	}
	if err := r.schemas.Register(result.Kind, registration.columns, registration.options); err != nil {
		return err
	}
	table, err := r.index.Table(result.Kind)
	if err != nil {
		return err
	}
	profile, err := r.resultProfile(table, registration)
	if err != nil {
		return fmt.Errorf("result type %q: %w", result.Kind, err)
	}
	profile.Presenter = registration.presenter
	for _, view := range registration.views {
		if view.Name == strings.TrimPrefix(streamsProfile, "/") {
			return fmt.Errorf("result type %q: view name %q is the type's streams profile", result.Kind, view.Name)
		}
	}
	streams, err := r.streamsProfile(table, registration, profile)
	if err != nil {
		return fmt.Errorf("result type %q: %w", result.Kind, err)
	}
	result.Streams = streams.Name
	views, err := r.viewProfiles(table, profile, registration.views)
	if err != nil {
		return fmt.Errorf("result type %q: %w", result.Kind, err)
	}
	for _, view := range views {
		result.Views = append(result.Views, view.registered)
	}
	registered := registeredResult{RegisteredResultType: result, profile: profile}
	if registration.options.Dynamic {
		registered.registration, registered.tableColumns = &registration, len(table.Columns)
	}
	r.results[result.Profile] = registered
	r.results[streams.Name] = registeredResult{RegisteredResultType: result, profile: streams, streams: true}
	if registration.enrich != nil {
		names := make([]string, len(registration.enrichColumns))
		for index, column := range registration.enrichColumns {
			names[index] = column.Name
		}
		r.enrichments[result.Kind] = enrichment{enrich: registration.enrich, columns: names}
	}
	baseOnly := baseOnlyParams(profile)
	for _, view := range views {
		r.results[view.profile.Name] = registeredResult{RegisteredResultType: result, profile: view.profile, view: true, baseOnly: baseOnly}
	}
	return nil
}

// resultProfile is the profile over one kind's index table. Every edge of the
// seq window binds as a placeholder, the time window binds as a filter on the
// time column so an absent edge leaves it open, and seq breaks every tie, which
// is what lets the engine page it past the first page.
// streamsProfile is the type's profile reading several streams at once, which
// the streams param lists: the base profile's rows of each, the stream id
// shown, newest first across them when the type has a time column, then by
// stream and seq.
func (r *Registry) streamsProfile(table sqlitetable.Table, registration registration, base query.Profile) (query.Profile, error) {
	streamID, err := table.Physical(streamIDKey)
	if err != nil {
		return query.Profile{}, err
	}
	search, err := searchClause(table, registration.searchColumns)
	if err != nil {
		return query.Profile{}, err
	}
	profile := base
	profile.Name = registration.result.Profile + streamsProfile
	profile.Query = table.Select() + fmt.Sprintf(` WHERE %s IN ({{.params.%s}})`, streamID, streamsParam) + search
	params := []query.ParamDef{{
		Name: streamsParam, Label: "Streams", Type: query.ParamTypeList, Required: true,
		Description: "The record streams to read, merged; a routed store lists <route>:<stream>",
	}}
	for _, param := range base.Params {
		switch param.Name {
		case streamParam, afterSeqParam, toSeqParam:
		default:
			params = append(params, param)
		}
	}
	profile.Params = params
	profile.Columns = slices.Clone(base.Columns)
	for index := range profile.Columns {
		if profile.Columns[index].Name == streamIDKey {
			profile.Columns[index].Hidden, profile.Columns[index].Label = false, "Stream"
		}
	}
	profile.Order = query.Order{{Column: streamIDKey}, {Column: seqColumn, Unique: true}}
	if registration.timeColumn != "" {
		profile.Order = append(query.Order{{Column: registration.timeColumn, Desc: true}}, profile.Order...)
	}
	if err := validateProfile(profile); err != nil {
		return query.Profile{}, err
	}
	return profile, nil
}

// withInferred is a dynamic type's columns with every column its table gained
// beyond them, other than the store's own, as the table types it.
func withInferred(declared, table []query.ColumnDef) []query.ColumnDef {
	columns := slices.Clone(declared)
	for _, column := range table {
		if column.Name == seqColumn || column.Name == streamIDKey ||
			slices.ContainsFunc(columns, func(other query.ColumnDef) bool { return other.Name == column.Name }) {
			continue
		}
		columns = append(columns, query.ColumnDef{Name: column.Name, Type: column.Type})
	}
	return columns
}

// matchStrings gives every string column declaring no filter of its own a
// match filter, so a record type's text columns select by the MatchItem
// patterns a user types everywhere else, rather than by exact value.
func matchStrings(columns []query.ColumnDef) []query.ColumnDef {
	matched := slices.Clone(columns)
	for index, column := range matched {
		if column.Type == query.ColumnTypeString && column.Filter == nil {
			matched[index].Filter = &query.ColumnFilterDef{Kind: query.ColumnFilterKindMatch}
		}
	}
	return matched
}

func (r *Registry) resultProfile(table sqlitetable.Table, registration registration) (query.Profile, error) {
	window, err := streamWindow(table)
	if err != nil {
		return query.Profile{}, err
	}
	timeColumn := registration.timeColumn
	order := query.Order{{Column: seqColumn, Unique: true}}
	if timeColumn != "" {
		order = append(query.Order{{Column: timeColumn, Desc: true}}, order...)
	}
	columns := registration.columns
	if registration.options.Dynamic {
		columns = withInferred(columns, table.Columns)
	}
	profileColumns := append([]query.ColumnDef{{Name: seqColumn, Label: "Seq", Type: query.ColumnTypeNumber, Format: api.FormatInteger}}, matchStrings(columns)...)
	for _, column := range registration.enrichColumns {
		column.Computed = true
		profileColumns = append(profileColumns, column)
	}
	profileColumns = append(profileColumns, query.ColumnDef{Name: streamIDKey, Type: query.ColumnTypeString, Hidden: true})
	providerType := indexProviderType
	if registration.follow || registration.enrich != nil {
		providerType = ProviderType
	}
	search, err := searchClause(table, registration.searchColumns)
	if err != nil {
		return query.Profile{}, err
	}
	hierarchy, err := hierarchyClause(table, registration.hierarchy)
	if err != nil {
		return query.Profile{}, err
	}
	profile := query.Profile{
		Name: registration.result.Profile, Virtual: true, ReadOnly: true,
		Provider: query.ProviderConfig{Type: providerType, Connection: r.connectionReference()},
		Query:    window + search + hierarchy,
		Params:   append(append(resultParams(timeColumn, registration.defaultFrom), searchParams(registration.searchColumns)...), hierarchyParams(registration.hierarchy)...),
		Columns:  sqlitetable.ProfileColumns(profileColumns),
		Order:    order,
		Limits:   resultLimits(),
		Output:   resultOutputs(),
	}
	if err := validateProfile(profile); err != nil {
		return query.Profile{}, err
	}
	return profile, nil
}

func resultLimits() *query.RowLimits {
	return &query.RowLimits{PageSize: 100, MaxPageSize: 500, MaxExportRows: MaxExportRows}
}

func resultOutputs() []string {
	return []string{"table", "json", "ndjson", "yaml", "csv", "markdown", "html", "excel", "pdf"}
}

// resultParams address a stream and, optionally, a seq window of it: after seq
// 0 through the largest seq there can be, the whole stream, by default. A type
// with a time column also takes a from/to time window over it, from starting
// at defaultFrom and both open when nothing names them.
func resultParams(timeColumn, defaultFrom string) []query.ParamDef {
	params := []query.ParamDef{
		{Name: streamParam, Label: "Stream", Required: true, Description: "The record stream to read"},
		{Name: afterSeqParam, Label: "After seq", Type: query.ParamTypeNumber, Default: int64(0), Description: "Read the rows after this seq"},
		{Name: toSeqParam, Label: "Through seq", Type: query.ParamTypeNumber, Default: int64(math.MaxInt64), Description: "Read the rows up to and including this seq"},
	}
	if timeColumn == "" {
		return params
	}
	from := query.ParamDef{
		Name: fromParam, Label: "From", Type: query.ParamTypeDateTime, Role: query.ParamRoleTimeFrom, Field: timeColumn,
		Description: "Read the rows at or after this time: date math such as now-12h, or RFC3339",
	}
	if defaultFrom != "" {
		from.Default = defaultFrom
	}
	return append(params, from, query.ParamDef{
		Name: toParam, Label: "To", Type: query.ParamTypeDateTime, Role: query.ParamRoleTimeTo, Field: timeColumn,
		Description: "Read the rows before this time: date math such as now, or RFC3339",
	})
}

// WindowParams are the params of a result profile that read stream's rows
// after seq afterSeq through seq toSeq; a toSeq of 0 reads to the end.
func WindowParams(stream string, afterSeq, toSeq int64) map[string]any {
	params := map[string]any{streamParam: stream, afterSeqParam: afterSeq}
	if toSeq > 0 {
		params[toSeqParam] = toSeq
	}
	return params
}

func (r *Registry) connectionReference() string {
	return "connection://" + r.connection.Namespace + "/" + r.connection.Name
}

// ResultTypes lists the registered result types by kind.
func (r *Registry) ResultTypes() []RegisteredResultType {
	r.mu.RLock()
	defer r.mu.RUnlock()
	types := make([]RegisteredResultType, 0, len(r.results))
	for _, result := range r.results {
		if !result.view && !result.streams {
			types = append(types, result.RegisteredResultType)
		}
	}
	sort.Slice(types, func(i, j int) bool { return types[i].Kind < types[j].Kind })
	return types
}
