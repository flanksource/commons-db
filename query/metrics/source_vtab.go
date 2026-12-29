package metrics

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/flanksource/commons-db/plugin/datasource"
	"modernc.org/sqlite/vtab"
)

// SourceTables lets SQL read a data source's tables. Each argument of a table
// is a hidden column, given by comparing it with = or by calling the table:
// `configs('type=AWS::EC2')`.
type SourceTables struct {
	Tables []datasource.Table
	// Read answers every row of table for arguments, converted and checked.
	Read func(table string, arguments map[string]any) ([]map[string]any, error)
}

func (s *SourceTables) names() []string {
	if s == nil {
		return nil
	}
	names := make([]string, len(s.Tables))
	for i, table := range s.Tables {
		names[i] = table.Name
	}
	return names
}

func init() {
	if err := vtab.RegisterModule(nil, "cdb_source", sourceModule{}); err != nil {
		panic(err)
	}
}

// As with range queries, modules are process-global and each Execute binds its
// tables under its own keys.
var (
	boundTables    sync.Map
	boundTableKeys atomic.Int64
)

type boundTable struct {
	datasource.Table
	read func(table string, arguments map[string]any) ([]map[string]any, error)
}

func attachSource(ctx context.Context, db *sql.DB, source *SourceTables) (func(), error) {
	var keys []string
	release := func() {
		for _, key := range keys {
			boundTables.Delete(key)
		}
	}
	for _, table := range source.Tables {
		key := fmt.Sprintf("source_%d", boundTableKeys.Add(1))
		keys = append(keys, key)
		boundTables.Store(key, boundTable{Table: table, read: source.Read})
		if _, err := db.ExecContext(ctx, "CREATE VIRTUAL TABLE temp."+quote(table.Name)+" USING cdb_source("+key+")"); err != nil {
			release()
			return nil, fmt.Errorf("table %s: %w", table.Name, err)
		}
	}
	return release, nil
}

type sourceModule struct{}

func (sourceModule) Create(ctx vtab.Context, args []string) (vtab.Table, error) {
	if len(args) < 4 {
		return nil, fmt.Errorf("cdb_source requires a table key")
	}
	bound, ok := boundTables.Load(strings.TrimSpace(args[3]))
	if !ok {
		return nil, fmt.Errorf("cdb_source table %q is not bound", args[3])
	}
	table := &sourceTable{boundTable: bound.(boundTable), cache: map[string][]map[string]any{}}
	defs := make([]string, 0, len(table.Columns)+len(table.Arguments))
	for _, column := range table.Columns {
		defs = append(defs, quote(column.Name)+" "+affinity(column.Type))
	}
	for _, argument := range table.Arguments {
		defs = append(defs, quote(argument.Name)+" HIDDEN")
	}
	return table, ctx.Declare("CREATE TABLE x(" + strings.Join(defs, ", ") + ")")
}

func (m sourceModule) Connect(ctx vtab.Context, args []string) (vtab.Table, error) {
	return m.Create(ctx, args)
}

func affinity(typ datasource.ValueType) string {
	switch typ {
	case datasource.TypeInteger, datasource.TypeBoolean:
		return "INTEGER"
	case datasource.TypeReal:
		return "REAL"
	}
	return "TEXT"
}

// sourceTable memoises each set of arguments it read: SQLite rescans the inner
// side of a join once per outer row, and each scan must not read again.
type sourceTable struct {
	boundTable
	mu    sync.Mutex
	cache map[string][]map[string]any
}

// incompleteCost keeps SQLite from a plan that reads the table before it has an
// argument another table gives, when any other plan exists. Filter and Column
// refuse the plan if it is chosen all the same.
const incompleteCost = 1e15

// BestIndex records which arguments = gives, in IdxStr and in ArgIndex order.
func (t *sourceTable) BestIndex(info *vtab.IndexInfo) error {
	info.EstimatedRows, info.EstimatedCost = 1000, 1000
	given, equated := map[int]bool{}, map[int]bool{}
	slots := []string{}
	for _, constraint := range info.Constraints {
		argument := constraint.Column - len(t.Columns)
		if argument >= 0 {
			if constraint.Op != vtab.OpEQ {
				return t.notGiven(argument)
			}
			equated[argument] = true
		}
	}
	for i, constraint := range info.Constraints {
		argument := constraint.Column - len(t.Columns)
		if argument < 0 || given[argument] {
			continue
		}
		if !constraint.Usable {
			info.EstimatedCost = incompleteCost
			continue
		}
		given[argument] = true
		info.Constraints[i].ArgIndex = len(slots)
		info.Constraints[i].Omit = true
		slots = append(slots, strconv.Itoa(argument))
	}
	for i, argument := range t.Arguments {
		if argument.Required && !given[i] {
			if !equated[i] {
				return fmt.Errorf("table %s requires the argument %q", t.Name, argument.Name)
			}
			info.EstimatedCost = incompleteCost
		}
	}
	info.IdxStr = strings.Join(slots, ",")
	return nil
}

func (t *sourceTable) notGiven(argument int) error {
	return argumentError(t.Name, t.Arguments[argument].Name)
}

func argumentError(table, argument string) error {
	return fmt.Errorf("table %s: %q is an argument, which only = with a known value can give", table, argument)
}

// SQLite rewrites singleton IN lists as equality before BestIndex.
func (s *SourceTables) validatePredicates(table node, name string) error {
	if s == nil {
		return nil
	}
	alias := name
	if a, ok := table.Args["alias"].(node); ok {
		alias = a.Name()
	}
	scope := selectOf(table)
	for _, in := range scope.FindAll("In") {
		column, _ := in.Args["this"].(node)
		if selectOf(in) != scope || column == nil || column.Class != "Column" {
			continue
		}
		if q, ok := column.Args["table"].(node); ok && !strings.EqualFold(q.Name(), alias) {
			continue
		}
		for _, spec := range s.Tables {
			if !strings.EqualFold(spec.Name, name) {
				continue
			}
			for _, argument := range spec.Arguments {
				if strings.EqualFold(column.Name(), argument.Name) {
					return argumentError(name, argument.Name)
				}
			}
		}
	}
	return nil
}

func (t *sourceTable) Open() (vtab.Cursor, error) { return &sourceCursor{table: t}, nil }
func (t *sourceTable) Disconnect() error          { return nil }
func (t *sourceTable) Destroy() error             { return nil }

func (t *sourceTable) rows(arguments map[string]any) ([]map[string]any, error) {
	if err := t.CheckArguments(arguments); err != nil {
		return nil, err
	}
	key, err := json.Marshal(arguments)
	if err != nil {
		return nil, fmt.Errorf("table %s arguments: %w", t.Name, err)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if rows, ok := t.cache[string(key)]; ok {
		return rows, nil
	}
	rows, err := t.read(t.Name, arguments)
	if err != nil {
		return nil, fmt.Errorf("table %s: %w", t.Name, err)
	}
	t.cache[string(key)] = rows
	return rows, nil
}

type sourceCursor struct {
	table *sourceTable
	// given are the arguments as SQL gave them, by their index.
	given map[int]vtab.Value
	rows  []map[string]any
	index int
}

func (c *sourceCursor) Filter(_ int, slots string, values []vtab.Value) error {
	c.index, c.given = 0, map[int]vtab.Value{}
	arguments := map[string]any{}
	for i, value := range values {
		slot, err := strconv.Atoi(strings.Split(slots, ",")[i])
		if err != nil {
			return fmt.Errorf("table %s: argument slots %q: %w", c.table.Name, slots, err)
		}
		argument := c.table.Arguments[slot]
		if value == nil {
			return fmt.Errorf("table %s: argument %q is NULL", c.table.Name, argument.Name)
		}
		if arguments[argument.Name], err = argument.Convert(value); err != nil {
			return fmt.Errorf("table %s: %w", c.table.Name, err)
		}
		c.given[slot] = value
	}
	var err error
	c.rows, err = c.table.rows(arguments)
	return err
}

func (c *sourceCursor) Next() error { c.index++; return nil }
func (c *sourceCursor) Eof() bool   { return c.index >= len(c.rows) }

// Column refuses to read an argument = did not give. As NULL it would match
// nothing, and a condition such as LIKE would answer no rows and no reason.
func (c *sourceCursor) Column(col int) (vtab.Value, error) {
	if col >= len(c.table.Columns) {
		argument := col - len(c.table.Columns)
		if value, ok := c.given[argument]; ok {
			return value, nil
		}
		return nil, c.table.notGiven(argument)
	}
	name := c.table.Columns[col].Name
	value, err := profileCell(c.rows[c.index][name])
	if err != nil {
		return nil, fmt.Errorf("table %s column %q: %w", c.table.Name, name, err)
	}
	if yes, ok := value.(bool); ok {
		if yes {
			return int64(1), nil
		}
		return int64(0), nil
	}
	return value, nil
}

func (c *sourceCursor) Rowid() (int64, error) { return int64(c.index), nil }
func (c *sourceCursor) Close() error          { return nil }
