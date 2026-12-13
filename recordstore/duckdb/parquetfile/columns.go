package parquetfile

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// columnType is the parquet type a column's values share.
type columnType int

const (
	typeNone columnType = iota
	typeString
	typeBool
	typeInt
	typeFloat

	// typeJSON is a VARCHAR column holding each value's JSON text: a nested
	// value, a column mixing types, an explicit null kept apart from an absent
	// value, or a number whose text no BIGINT or DOUBLE reproduces.
	typeJSON
)

var sqlTypes = map[columnType]string{
	typeNone: "VARCHAR", typeString: "VARCHAR", typeBool: "BOOLEAN", typeInt: "BIGINT", typeFloat: "DOUBLE", typeJSON: "VARCHAR",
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

func (c *columns) names() []string {
	names := make([]string, 0, len(c.types))
	for name := range c.types {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// jsonNames is the columns holding JSON text, comma separated, as the
// recordstore.json key-value metadata names them.
func (c *columns) jsonNames() string {
	var names []string
	for _, name := range c.names() {
		if c.types[name] == typeJSON {
			names = append(names, name)
		}
	}
	return strings.Join(names, ",")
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

// cell is value as the appender takes it for a column of type column.
func cell(column columnType, value any, present bool) (any, error) {
	if !present || (value == nil && column != typeJSON) {
		return nil, nil
	}
	switch column {
	case typeInt:
		return asInt(value), nil
	case typeFloat:
		return asFloat(value), nil
	case typeJSON:
		if raw, ok := value.(json.RawMessage); ok {
			return string(raw), nil
		}
		encoded, err := json.Marshal(value)
		return string(encoded), err
	default:
		return value, nil
	}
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
