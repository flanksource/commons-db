package parquet

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	pqmetadata "github.com/apache/arrow-go/v18/parquet/metadata"
)

// columnType is the parquet type a column's values share.
type columnType int

const (
	typeNone columnType = iota
	typeString
	typeBool
	typeInt
	typeFloat

	// typeJSON is a string column holding each value's JSON text: a nested
	// value, a column mixing types, an explicit null kept apart from an
	// absent value, or a number whose text no int64 or double reproduces.
	typeJSON
)

// jsonMetadata is the file's key-value metadata naming, comma separated, the
// columns holding JSON text, decoded back on read. The DuckDB codec in
// recordstore/duckdb writes and reads the same key.
const jsonMetadata = "recordstore.json"

var arrowTypes = map[columnType]arrow.DataType{
	typeNone: arrow.BinaryTypes.String, typeString: arrow.BinaryTypes.String, typeBool: arrow.FixedWidthTypes.Boolean,
	typeInt: arrow.PrimitiveTypes.Int64, typeFloat: arrow.PrimitiveTypes.Float64, typeJSON: arrow.BinaryTypes.String,
}

// columns is the type of every column rows hold. keepNulls keeps an explicit
// null apart from an absent value, which takes the column to JSON.
type columns struct {
	types     map[string]columnType
	keepNulls bool
}

func (c *columns) add(row map[string]any) {
	for name, value := range row {
		found := typeOf(value, c.keepNulls)
		current, seen := c.types[name]
		switch {
		case !seen || current == typeNone:
			c.types[name] = found
		case found == typeNone || found == current:
		case (current == typeInt && found == typeFloat) || (current == typeFloat && found == typeInt):
			c.types[name] = typeFloat
		default:
			c.types[name] = typeJSON
		}
	}
}

// schema is the columns as an arrow schema, sorted by name after leading, the
// column names, and the JSON text columns' names, comma separated.
func (c *columns) schema(leading ...arrow.Field) (*arrow.Schema, []string, string) {
	names := make([]string, 0, len(c.types))
	for name := range c.types {
		names = append(names, name)
	}
	slices.Sort(names)
	fields := slices.Clone(leading)
	var jsonNames []string
	for _, name := range names {
		fields = append(fields, arrow.Field{Name: name, Type: arrowTypes[c.types[name]], Nullable: true})
		if c.types[name] == typeJSON {
			jsonNames = append(jsonNames, name)
		}
	}
	return arrow.NewSchema(fields, nil), names, strings.Join(jsonNames, ",")
}

// jsonColumns is the columns the file's jsonMetadata names.
func jsonColumns(metadata pqmetadata.KeyValueMetadata) map[string]bool {
	found := map[string]bool{}
	if names := metadata.FindValue(jsonMetadata); names != nil {
		for _, name := range strings.Split(*names, ",") {
			found[name] = true
		}
	}
	return found
}

func typeOf(value any, keepNulls bool) columnType {
	switch typed := value.(type) {
	case nil:
		if keepNulls {
			return typeJSON
		}
		return typeNone
	case string:
		return typeString
	case json.RawMessage:
		return typeJSON
	case bool:
		return typeBool
	case int, int8, int16, int32, int64, uint8, uint16, uint32:
		return typeInt
	case float32, float64:
		return typeFloat
	case json.Number:
		text := typed.String()
		if whole, err := typed.Int64(); err == nil && strconv.FormatInt(whole, 10) == text {
			return typeInt
		}
		if fraction, err := typed.Float64(); err == nil && strconv.FormatFloat(fraction, 'g', -1, 64) == text {
			return typeFloat
		}
		return typeJSON
	default:
		return typeJSON
	}
}

func appendValue(builder array.Builder, column columnType, value any, present bool) error {
	if !present || (value == nil && column != typeJSON) {
		builder.AppendNull()
		return nil
	}
	switch column {
	case typeString, typeNone:
		builder.(*array.StringBuilder).Append(value.(string))
	case typeBool:
		builder.(*array.BooleanBuilder).Append(value.(bool))
	case typeInt:
		builder.(*array.Int64Builder).Append(asInt(value))
	case typeFloat:
		builder.(*array.Float64Builder).Append(asFloat(value))
	case typeJSON:
		if raw, ok := value.(json.RawMessage); ok {
			builder.(*array.StringBuilder).Append(string(raw))
			return nil
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		builder.(*array.StringBuilder).Append(string(encoded))
	}
	return nil
}

func asInt(value any) int64 {
	switch typed := value.(type) {
	case int:
		return int64(typed)
	case int8:
		return int64(typed)
	case int16:
		return int64(typed)
	case int32:
		return int64(typed)
	case uint8:
		return int64(typed)
	case uint16:
		return int64(typed)
	case uint32:
		return int64(typed)
	case json.Number:
		whole, _ := typed.Int64()
		return whole
	default:
		return value.(int64)
	}
}

func asFloat(value any) float64 {
	switch typed := value.(type) {
	case float32:
		return float64(typed)
	case float64:
		return typed
	case json.Number:
		fraction, _ := typed.Float64()
		return fraction
	default:
		return float64(asInt(value))
	}
}

// valueAt is column's value at index: numbers as json.Number, a JSON column's
// text decoded with numbers kept whole. present is false for a null.
func valueAt(column arrow.Array, isJSON bool, index int) (any, bool, error) {
	if column.IsNull(index) {
		return nil, false, nil
	}
	switch typed := column.(type) {
	case *array.String:
		if !isJSON {
			return typed.Value(index), true, nil
		}
		value, err := decodeJSON(typed.Value(index))
		return value, true, err
	case *array.Boolean:
		return typed.Value(index), true, nil
	case *array.Int64:
		return json.Number(strconv.FormatInt(typed.Value(index), 10)), true, nil
	case *array.Float64:
		return json.Number(strconv.FormatFloat(typed.Value(index), 'g', -1, 64)), true, nil
	default:
		return nil, false, fmt.Errorf("a %s column is not one the codec writes", column.DataType())
	}
}

func decodeJSON(text string) (any, error) {
	var value any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("decode JSON column value: %w", err)
	}
	return value, nil
}
