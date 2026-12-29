package datasource

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"reflect"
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
		return objectOrList(value)
	}
	return nil, fmt.Errorf("unknown type %q", typ)
}

func objectOrList(value any) (any, error) {
	if encoded, ok := value.(string); ok {
		var err error
		if value, err = decodeJSON(encoded); err != nil {
			return nil, err
		}
	}
	if kind := reflect.ValueOf(value).Kind(); kind != reflect.Map && kind != reflect.Slice {
		return nil, fmt.Errorf("got %T, not an object or a list", value)
	}
	return value, nil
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
		return wholeNumber(number.String())
	}
	if real, ok := value.(float64); ok {
		if real != math.Trunc(real) || math.Abs(real) >= 1<<53 {
			return nil, fmt.Errorf("got %v", real)
		}
		return int64(real), nil
	}
	return strconv.ParseInt(fmt.Sprint(value), 10, 64)
}

// wholeNumber reads text such as 12, 1.0 or 1e3 with enough precision for every
// digit, since a float64 would round 1.0000000000000001 to a whole number.
func wholeNumber(text string) (any, error) {
	exact, _, err := big.ParseFloat(text, 10, uint(64+4*len(text)), big.ToNearestEven)
	if err != nil {
		return nil, err
	}
	whole, accuracy := exact.Int64()
	if !exact.IsInt() || accuracy != big.Exact {
		return nil, fmt.Errorf("got %s", text)
	}
	return whole, nil
}
