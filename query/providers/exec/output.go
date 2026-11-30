package exec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/providers/internal/providerkit"
)

// parseOutput reads stdout as JSON values per the configured format, applies
// the JSONPath to each, and converts them to rows.
func parseOutput(stdout string, opts ExecOptions) ([]query.Row, error) {
	values, err := readValues(stdout)
	if err != nil {
		return nil, err
	}
	if err := checkShape(values, opts.format()); err != nil {
		return nil, err
	}
	rows := []query.Row{}
	for _, value := range values {
		if opts.JSONPath != "" {
			if value, err = providerkit.ApplyJSONPath(value, opts.JSONPath); err != nil {
				return nil, err
			}
		}
		valueRows, err := providerkit.RowsFromJSON(value)
		if err != nil {
			return nil, err
		}
		rows = append(rows, valueRows...)
	}
	return rows, nil
}

func readValues(stdout string) ([]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader([]byte(stdout)))
	var values []json.RawMessage
	for {
		var value json.RawMessage
		err := decoder.Decode(&value)
		if errors.Is(err, io.EOF) {
			return values, nil
		}
		if err != nil {
			return nil, fmt.Errorf("invalid json after %d value(s): %w", len(values), err)
		}
		values = append(values, value)
	}
}

func checkShape(values []json.RawMessage, format string) error {
	switch format {
	case formatJSON:
		if len(values) != 1 {
			return fmt.Errorf("format json wants exactly one json value, got %d", len(values))
		}
	case formatNDJSON:
		for i, value := range values {
			if value[0] == '[' {
				return fmt.Errorf("format ndjson wants one object per line, value %d is an array", i+1)
			}
		}
	}
	return nil
}
