// Package datasource adds sources of rows from executables. An executable named
// datasource-<type>, found in DATASOURCE_PLUGINS_DIR or on $PATH, answers reads
// of the tables it declares by speaking flanksource.datasources/v1 (see package
// plugin for the transport).
//
// A host opens a Registry over what Discover finds. A program serves the
// protocol by passing a Provider to Serve.
package datasource

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/plugin"
)

// Protocol is the version this package speaks.
const Protocol = "flanksource.datasources/v1"

// MethodRead reads one page of a table: ReadRequest → ReadResponse.
const MethodRead = "rows/read"

// DirVariable lists the directories searched before $PATH.
const DirVariable = "DATASOURCE_PLUGINS_DIR"

const prefix = "datasource-"

// Family is the datasource-<type> executables. problem is why a plugin may not
// add a type, such as a built-in of that name; "" when it may.
func Family(problem func(typ string) string) plugin.Family {
	return plugin.Family{Prefix: prefix, DirVariable: DirVariable, Problem: problem}
}

// Info is what a plugin says of the source it adds.
type Info struct {
	Protocol string `json:"protocol"`
	// Version is the plugin's own.
	Version string `json:"version,omitempty"`
	Type    string `json:"type"`
	Label   string `json:"label,omitempty"`
	Icon    string `json:"icon,omitempty"`
	// ConnectionTypes are the connections a read can use. A source that names any
	// is never read without one; one that names none takes none.
	ConnectionTypes []string `json:"connectionTypes,omitempty"`
	Tables          []Table  `json:"tables"`
}

// ValueType is the type of a column or an argument.
type ValueType string

const (
	TypeText    ValueType = "text"
	TypeInteger ValueType = "integer"
	TypeReal    ValueType = "real"
	TypeBoolean ValueType = "boolean"
	TypeTime    ValueType = "time"
	// TypeJSON is an object or a list, which SQL sees as its JSON text.
	TypeJSON ValueType = "json"
)

var valueTypes = []ValueType{TypeText, TypeInteger, TypeReal, TypeBoolean, TypeTime, TypeJSON}

type Table struct {
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Columns     []Column   `json:"columns"`
	Arguments   []Argument `json:"arguments,omitempty"`
}

type Column struct {
	Name        string    `json:"name"`
	Type        ValueType `json:"type"`
	Description string    `json:"description,omitempty"`
}

// Argument narrows what a read returns. In SQL it is a hidden column compared
// with =, so it shares the columns' names.
type Argument struct {
	Name        string    `json:"name"`
	Type        ValueType `json:"type"`
	Required    bool      `json:"required,omitempty"`
	Description string    `json:"description,omitempty"`
}

// Connection is the resolved connection a read uses.
type Connection struct {
	Name       string            `json:"name"`
	Type       string            `json:"type"`
	URL        string            `json:"url,omitempty"`
	Username   string            `json:"username,omitempty"`
	Password   string            `json:"password,omitempty"`
	Properties map[string]string `json:"properties,omitempty"`
}

type ReadRequest struct {
	Table      string         `json:"table"`
	Arguments  map[string]any `json:"arguments,omitempty"`
	Connection *Connection    `json:"connection,omitempty"`
	// Cursor is the Next of the page before; "" is the first page.
	Cursor string `json:"cursor,omitempty"`
	// Limit is the most rows to answer; the plugin may answer fewer.
	Limit int `json:"limit"`
}

type ReadResponse struct {
	Rows Rows `json:"rows"`
	// Next is the cursor of the page after; "" when this is the last.
	Next string `json:"next,omitempty"`
	// Truncated reports that the source holds rows no page will answer.
	Truncated bool `json:"truncated,omitempty"`
	// Warnings are facts the rows leave out, such as a row the source could not
	// name. Each is answered on one page only.
	Warnings []Warning `json:"warnings,omitempty"`
}

type Warning struct {
	Source  string `json:"source"`
	Message string `json:"message"`
	Count   int    `json:"count,omitempty"`
}

// Rows decode a whole number as an int64, so that an id past 2^53 is kept.
type Rows []map[string]any

func (r *Rows) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var rows []map[string]any
	if err := decoder.Decode(&rows); err != nil {
		return err
	}
	for _, row := range rows {
		for key, value := range row {
			row[key] = number(value)
		}
	}
	*r = rows
	return nil
}

func number(value any) any {
	switch value := value.(type) {
	case json.Number:
		if whole, err := value.Int64(); err == nil {
			return whole
		}
		if real, err := value.Float64(); err == nil {
			return real
		}
		return value.String()
	case []any:
		for i := range value {
			value[i] = number(value[i])
		}
	case map[string]any:
		for key := range value {
			value[key] = number(value[key])
		}
	}
	return value
}

// Table is the table named name, or an error listing those there are.
func (i Info) Table(name string) (Table, error) {
	at := slices.IndexFunc(i.Tables, func(t Table) bool { return t.Name == name })
	if at < 0 {
		names := make([]string, 0, len(i.Tables))
		for _, table := range i.Tables {
			names = append(names, table.Name)
		}
		return Table{}, plugin.Refuse(plugin.ReasonNotFound, "%s has no table %q (it has: %s)", i.Type, name, strings.Join(names, ", "))
	}
	return i.Tables[at], nil
}

// Validate is what is wrong with the declaration.
func (i Info) Validate() error {
	if len(i.Tables) == 0 {
		return fmt.Errorf("data source %s declares no tables", i.Type)
	}
	var problems []error
	seen := map[string]bool{}
	for _, table := range i.Tables {
		if seen[strings.ToLower(table.Name)] {
			problems = append(problems, fmt.Errorf("table %q is declared twice", table.Name))
		}
		seen[strings.ToLower(table.Name)] = true
		problems = append(problems, table.validate())
	}
	return errors.Join(problems...)
}

func (t Table) validate() error {
	if t.Name == "" || len(t.Columns) == 0 {
		return fmt.Errorf("table %q needs a name and columns", t.Name)
	}
	var problems []error
	seen := map[string]bool{}
	check := func(name string, typ ValueType) {
		if name == "" || seen[strings.ToLower(name)] {
			problems = append(problems, fmt.Errorf("table %s: %q is empty, or names two of its columns and arguments", t.Name, name))
		}
		seen[strings.ToLower(name)] = true
		if !slices.Contains(valueTypes, typ) {
			problems = append(problems, fmt.Errorf("table %s: %s has the unknown type %q", t.Name, name, typ))
		}
	}
	for _, column := range t.Columns {
		check(column.Name, column.Type)
	}
	for _, argument := range t.Arguments {
		check(argument.Name, argument.Type)
	}
	return errors.Join(problems...)
}

// CheckArguments refuses an argument t does not have, and a required one that
// is missing or empty.
func (t Table) CheckArguments(arguments map[string]any) error {
	for _, name := range slices.Sorted(maps.Keys(arguments)) {
		if !slices.ContainsFunc(t.Arguments, func(a Argument) bool { return a.Name == name }) {
			return fmt.Errorf("table %s has no argument %q", t.Name, name)
		}
	}
	for _, argument := range t.Arguments {
		if value, ok := arguments[argument.Name]; argument.Required && (!ok || value == nil || value == "") {
			return fmt.Errorf("table %s requires the argument %q", t.Name, argument.Name)
		}
	}
	return nil
}
