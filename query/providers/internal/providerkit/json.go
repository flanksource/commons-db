package providerkit

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/ohler55/ojg/jp"

	"github.com/flanksource/commons-db/query"
)

// ApplyJSONPath extracts data from a JSON body using a JSONPath expression.
// An expression matching nothing is an error.
func ApplyJSONPath(body []byte, jsonPath string) ([]byte, error) {
	expr, err := jp.ParseString(jsonPath)
	if err != nil {
		return nil, fmt.Errorf("invalid jsonPath expression %q: %w", jsonPath, err)
	}

	var data any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("failed to parse json for jsonPath extraction: %w", err)
	}

	results := expr.Get(data)
	if len(results) == 0 {
		return nil, fmt.Errorf("jsonPath %q matched no data", jsonPath)
	}

	var extracted any
	if len(results) == 1 {
		extracted = results[0]
	} else {
		extracted = results
	}

	return json.Marshal(extracted)
}

// RowsFromJSON converts a JSON array of objects into one row per object, and a
// single JSON object into one row.
func RowsFromJSON(body []byte) ([]query.Row, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return []query.Row{}, nil
	}

	if trimmed[0] == '[' {
		var items []query.Row
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, fmt.Errorf("failed to parse json response array: %w", err)
		}
		return items, nil
	}

	var item map[string]any
	if err := json.Unmarshal(trimmed, &item); err != nil {
		return nil, fmt.Errorf("failed to parse json response object: %w", err)
	}

	return []query.Row{query.Row(item)}, nil
}
