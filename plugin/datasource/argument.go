package datasource

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"
)

// Convert is value as the argument's type, from what a template or SQL gives:
// text for any type, and 0 or 1 for a boolean.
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
		var decoded any
		err := json.Unmarshal([]byte(encoded), &decoded)
		return decoded, err
	}
	return nil, fmt.Errorf("unknown type %q", typ)
}

func text(value any) (any, error) {
	switch value := value.(type) {
	case string:
		return value, nil
	case bool, int, int64, float64:
		return fmt.Sprint(value), nil
	}
	return nil, fmt.Errorf("got %T", value)
}

func integer(value any) (any, error) {
	if real, ok := value.(float64); ok {
		if real != math.Trunc(real) || math.Abs(real) >= 1<<53 {
			return nil, fmt.Errorf("got %v", real)
		}
		return int64(real), nil
	}
	return strconv.ParseInt(fmt.Sprint(value), 10, 64)
}
