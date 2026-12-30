package plugin

import "encoding/json"

// Numbers is value, decoded with json.Decoder.UseNumber, with each whole number
// as an int64 and any other as a float64. A plain decode rounds a whole number
// past 2^53.
func Numbers(value any) any {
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
			value[i] = Numbers(value[i])
		}
	case map[string]any:
		for key := range value {
			value[key] = Numbers(value[key])
		}
	}
	return value
}
