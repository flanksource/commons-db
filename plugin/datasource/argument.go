package datasource

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
)

// Convert is value as the argument's type, from what a template or SQL gives:
// text for any type, and 0 or 1 for a boolean. Numbers inside TypeJSON are each
// a json.Number, which keeps every digit.
func (a Argument) Convert(value any) (any, error) {
	converted, err := convert(a.Type, value)
	if err != nil {
		return nil, fmt.Errorf("argument %s is not %s: %w", a.Name, a.Type, err)
	}
	return converted, nil
}

func convert(typ ValueType, value any) (any, error) {
	switch typ {
	case TypeText:
		return text(value)
	case TypeInteger:
		return integer(value)
	case TypeReal:
		return strconv.ParseFloat(fmt.Sprint(value), 64)
	case TypeBoolean:
		return strconv.ParseBool(fmt.Sprint(value))
	case TypeTime:
		if at, ok := value.(time.Time); ok {
			return at.Format(time.RFC3339Nano), nil
		}
		_, err := time.Parse(time.RFC3339Nano, fmt.Sprint(value))
		return value, err
	case TypeJSON:
		encoded, ok := value.(string)
		if !ok {
			return value, nil
		}
		return decodeJSON(encoded)
	}
	return nil, fmt.Errorf("unknown type %q", typ)
}

func decodeJSON(encoded string) (any, error) {
	decoder := json.NewDecoder(strings.NewReader(encoded))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("more follows the first JSON value")
	}
	return decoded, nil
}

func text(value any) (any, error) {
	switch value := value.(type) {
	case string:
		return value, nil
	case bool, int, int64, float64, json.Number:
		return fmt.Sprint(value), nil
	}
	return nil, fmt.Errorf("got %T", value)
}

func integer(value any) (any, error) {
	if number, ok := value.(json.Number); ok {
		if whole, err := number.Int64(); err == nil {
			return whole, nil
		}
		real, err := number.Float64()
		if err != nil {
			return nil, err
		}
		value = real
	}
	if real, ok := value.(float64); ok {
		if real != math.Trunc(real) || math.Abs(real) >= 1<<53 {
			return nil, fmt.Errorf("got %v", real)
		}
		return int64(real), nil
	}
	return strconv.ParseInt(fmt.Sprint(value), 10, 64)
}
