package datasources

import (
	"bytes"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strconv"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/plugin/datasource"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/metrics"
)

// provider reads one plugin's tables: the one provider.options.table names, or
// those the profile's SQL selects from.
type provider struct {
	typ      string
	registry *datasource.Registry
}

// readLimit is the page a read of a whole table asks for. The plugin answers
// fewer rows when they would not fit a frame.
const readLimit = 10_000

// naturalOrder is a row's position in the source's own order, which is the only
// order a page can be cut from.
var naturalOrder = query.Order{{Column: "~position", Unique: true}}

// Options are the profile's provider.options. Without a table, the profile's
// query is SQL over the source's tables.
type Options struct {
	Table string `json:"table,omitempty"`
	// Arguments narrow Table. An empty one is not given.
	Arguments Arguments `json:"arguments,omitempty"`
}

// Arguments keep each number as a json.Number, since a float64 would round one
// past 2^53.
type Arguments map[string]any

func (a *Arguments) UnmarshalJSON(encoded []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var decoded map[string]any
	if err := decoder.Decode(&decoded); err != nil {
		return err
	}
	*a = decoded
	return nil
}

func (p provider) Type() string { return p.typ }

func (p provider) PagingModes() query.PagingMode { return query.PagingOffset | query.PagingCursor }

func (p provider) NaturalOrder(query.ProviderConfig) (query.Order, error) { return naturalOrder, nil }

func (p provider) ParameterizesQuery(config query.ProviderConfig) bool {
	table := config.Options["table"]
	return table == nil || table == ""
}

// ParameterizeQuery binds parameters as the sqlite provider does, since the
// query runs in a SQLite workspace.
func (p provider) ParameterizeQuery(request query.QueryParameterizationRequest) (query.ParameterizedQuery, error) {
	sqlite, err := query.GetProvider("sqlite")
	if err != nil {
		return query.ParameterizedQuery{}, err
	}
	return sqlite.(query.QueryParameterizer).ParameterizeQuery(request)
}

// Execute answers bare rows, so it refuses a read that has more to say. A
// profile's own rows come from Pages, which carries it.
func (p provider) Execute(ctx context.Context, req query.ProviderRequest) ([]query.Row, error) {
	rows := []query.Row{}
	for page, err := range p.Pages(ctx, req, query.PageRequest{Limit: readLimit, ReadAll: true}) {
		if err != nil {
			return nil, err
		}
		if page.Truncated || len(page.Warnings) > 0 {
			return nil, fmt.Errorf("%s answered incomplete rows (truncated=%t, warnings=%v), which cannot be reported here: read them with a profile", p.typ, page.Truncated, page.Warnings)
		}
		rows = append(rows, page.Rows...)
	}
	return rows, nil
}

func (p provider) Pages(ctx context.Context, req query.ProviderRequest, page query.PageRequest) iter.Seq2[query.Page, error] {
	options, err := decodeOptions(req)
	if err != nil {
		return query.ErrorPage(fmt.Errorf("%s: %w", p.typ, err))
	}
	info, err := p.registry.Info(ctx, p.typ)
	if err != nil {
		return query.ErrorPage(err)
	}
	connection, err := resolveConnection(ctx, info, req.Connection)
	if err != nil {
		return query.ErrorPage(err)
	}
	start, err := startOf(req.Position, page)
	if err != nil {
		return query.ErrorPage(err)
	}
	if options.Table == "" {
		return p.sqlPages(ctx, req, sqlRead{info: info, connection: connection, start: start, limit: page.Limit})
	}
	arguments, err := tableArguments(info, options)
	if err != nil {
		return query.ErrorPage(err)
	}
	return p.tablePages(ctx, tableRead{
		start: start, limit: page.Limit,
		request: datasource.ReadRequest{Table: options.Table, Arguments: arguments, Connection: connection, Cursor: string(req.Position.State[query.ProviderStateKey])},
	})
}

func decodeOptions(req query.ProviderRequest) (Options, error) {
	for _, name := range slices.Sorted(maps.Keys(req.Options)) {
		if name != "table" && name != "arguments" {
			return Options{}, fmt.Errorf("unknown option %q: a data source takes table and arguments", name)
		}
	}
	options, err := query.DecodeOptions[Options](req.Options)
	if err != nil {
		return Options{}, err
	}
	switch {
	case (options.Table == "") == (req.Query == ""):
		return Options{}, fmt.Errorf("set either options.table or a SQL query over its tables")
	case options.Table == "" && len(options.Arguments) > 0:
		return Options{}, fmt.Errorf("options.arguments narrow options.table: give the query's in its WHERE clause")
	case len(req.Filters) > 0:
		return Options{}, fmt.Errorf("it cannot filter by %s: use a table argument, or a condition in SQL", req.Filters[0].Key)
	case len(req.Order) > 0 && req.Order.Fingerprint() != naturalOrder.Fingerprint():
		return Options{}, fmt.Errorf("it answers rows in its own order, not by %v: use ORDER BY in SQL", req.Order.Columns())
	}
	return options, nil
}

func tableArguments(info datasource.Info, options Options) (map[string]any, error) {
	table, err := info.Table(options.Table)
	if err != nil {
		return nil, err
	}
	arguments := maps.Clone(options.Arguments)
	maps.DeleteFunc(arguments, func(_ string, value any) bool { return value == nil || value == "" })
	if err := table.CheckArguments(arguments); err != nil {
		return nil, err
	}
	for _, argument := range table.Arguments {
		if value, ok := arguments[argument.Name]; ok {
			if arguments[argument.Name], err = argument.Convert(value); err != nil {
				return nil, fmt.Errorf("table %s: %w", table.Name, err)
			}
		}
	}
	return arguments, nil
}

func resolveConnection(ctx context.Context, info datasource.Info, reference string) (*datasource.Connection, error) {
	if reference == "" {
		return nil, nil
	}
	if !context.IsValidConnectionURL(reference) {
		return nil, fmt.Errorf("%s reads through a connection://<namespace>/<name> reference, and was given another form of connection", info.Type)
	}
	connection, err := ctx.HydrateConnectionByURL(reference)
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", reference, err)
	}
	if connection == nil {
		return nil, fmt.Errorf("connection %q not found", reference)
	}
	return &datasource.Connection{
		Name: connection.Name, Type: connection.Type, URL: connection.URL,
		Username: connection.Username, Password: connection.Password, Properties: connection.Properties,
	}, nil
}

// position is where a page starts: skip rows after index, itself the position
// the plugin's cursor stands at.
type position struct{ index, skip int }

func startOf(resume query.CursorPosition, page query.PageRequest) (position, error) {
	if len(resume.Keys) == 0 {
		return position{skip: page.Offset}, nil
	}
	text, _ := resume.Keys[0].(string)
	index, err := strconv.Atoi(text)
	if err != nil || index < 0 {
		return position{}, fmt.Errorf("cursor position %v is not a row number", resume.Keys[0])
	}
	if len(resume.State[query.ProviderStateKey]) == 0 {
		return position{skip: index}, nil
	}
	return position{index: index}, nil
}

func positionKeys(index int) []any { return []any{strconv.Itoa(index)} }

type tableRead struct {
	request datasource.ReadRequest
	start   position
	limit   int
}

func (p provider) tablePages(ctx context.Context, read tableRead) iter.Seq2[query.Page, error] {
	return func(yield func(query.Page, error) bool) {
		for {
			page, err := p.tablePage(ctx, &read)
			if err != nil {
				yield(query.Page{}, err)
				return
			}
			if !yield(page, nil) || !page.HasMore {
				return
			}
		}
	}
}

// tablePage fills one page, asking for only what it lacks so that the plugin's
// cursor always stands at the page's end. A page left short would put the next
// offset past rows nobody was given.
func (p provider) tablePage(ctx context.Context, read *tableRead) (query.Page, error) {
	page := query.Page{Rows: []query.Row{}, HasMore: true}
	for page.HasMore && len(page.Rows) < read.limit {
		read.request.Limit = min(min(read.start.skip, readLimit)+min(read.limit-len(page.Rows), readLimit), readLimit)
		answer, err := p.registry.Read(ctx, p.typ, read.request)
		if err != nil {
			return query.Page{}, err
		}
		if answer.Next != "" && answer.Next == read.request.Cursor {
			return query.Page{}, fmt.Errorf("%s answered the same cursor twice reading %s", p.typ, read.request.Table)
		}
		skipped := min(read.start.skip, len(answer.Rows))
		read.start.skip -= skipped
		read.start.index += len(answer.Rows)
		read.request.Cursor = answer.Next
		page.Rows = append(page.Rows, answer.Rows[skipped:]...)
		page.HasMore = answer.Next != ""
		page.Truncated = page.Truncated || answer.Truncated
		page.Warnings = append(page.Warnings, warnings(answer.Warnings)...)
	}
	if page.HasMore {
		page.NextKeys = positionKeys(read.start.index)
		page.State = map[string][]byte{query.ProviderStateKey: []byte(read.request.Cursor)}
	}
	return page, nil
}

func warnings(answered []datasource.Warning) []query.Warning {
	converted := make([]query.Warning, len(answered))
	for i, warning := range answered {
		converted[i] = query.Warning(warning)
	}
	return converted
}

type sqlRead struct {
	info       datasource.Info
	connection *datasource.Connection
	start      position
	limit      int
}

// sqlPages runs the whole statement and cuts pages from its rows. What the
// tables and profiles it read had to warn of is on the first.
func (p provider) sqlPages(ctx context.Context, req query.ProviderRequest, read sqlRead) iter.Seq2[query.Page, error] {
	var first query.Page
	rows, err := metrics.Execute(ctx, metrics.Request{
		SQL: req.Query, Args: req.QueryArgs,
		Profiles: query.ProfileTables(ctx, req.Params, func(result *query.Result) {
			first.Truncated = first.Truncated || result.Truncated
			first.Warnings = append(first.Warnings, result.Warnings...)
		}),
		Source: &metrics.SourceTables{Tables: read.info.Tables, Read: func(table string, arguments map[string]any) ([]map[string]any, error) {
			request := datasource.ReadRequest{Table: table, Arguments: arguments, Connection: read.connection, Limit: readLimit}
			rows := []map[string]any{}
			for answer, err := range p.registry.Pages(ctx, p.typ, request) {
				if err != nil {
					return nil, err
				}
				first.Truncated = first.Truncated || answer.Truncated
				first.Warnings = append(first.Warnings, warnings(answer.Warnings)...)
				rows = append(rows, answer.Rows...)
			}
			return rows, nil
		}},
	}, nil)
	if err != nil {
		return query.ErrorPage(err)
	}
	return func(yield func(query.Page, error) bool) {
		for start := min(read.start.index+read.start.skip, len(rows)); ; {
			end := start + min(read.limit, len(rows)-start)
			page := query.Page{Rows: rows[start:end], HasMore: end < len(rows), Total: &query.Total{Value: int64(len(rows)), Exact: !first.Truncated}}
			page.Truncated, page.Warnings, first.Warnings = first.Truncated, first.Warnings, nil
			if page.HasMore {
				page.NextKeys = positionKeys(end)
			}
			if !yield(page, nil) || !page.HasMore {
				return
			}
			start = end
		}
	}
}
