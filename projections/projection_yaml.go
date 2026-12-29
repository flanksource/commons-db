package projections

import (
	"errors"
	"fmt"
	"math"

	dbAPI "github.com/flanksource/commons-db/api"
	"github.com/goccy/go-yaml"
	"github.com/samber/oops"
)

// projectionYAMLError converts a goccy/go-yaml error into an oops error carrying the
// token position as structured context.
//
// goccy's yaml.Error implementations (SyntaxError, TypeError, DuplicateKeyError, ...) hold a
// *token.Token, and goccy tokens are a doubly linked list spanning every token in the document.
// Any reflection-based renderer — Gomega's failure formatter, spew, a struct logger — walks that
// list and prints the whole stream. The position, the offending token and goccy's annotated
// source excerpt are read here and stored as scalars, and the original error is deliberately not
// wrapped so the token graph stays unreachable from the returned error.
func projectionYAMLError(err error) error {
	if err == nil {
		return nil
	}
	var yamlErr yaml.Error
	if !errors.As(err, &yamlErr) {
		return err
	}
	builder := oops.Code(dbAPI.EINVALID).With("yaml.type", fmt.Sprintf("%T", yamlErr))
	if token := yamlErr.GetToken(); token != nil {
		builder = builder.With(
			"yaml.line", token.Position.Line,
			"yaml.column", token.Position.Column,
			"yaml.offset", token.Position.Offset,
			"yaml.indent", token.Position.IndentNum,
			"yaml.token", token.Value,
		)
	}
	return builder.Errorf("%s", yamlErr.FormatError(false, true))
}

// wholeNumbers is value with each integral float as an integer. Every number of a
// JSON source is a float64, which YAML writes as 7.0, so a target that says 7 would
// be rewritten by each run. It copies, since value can be part of the source itself.
func wholeNumbers(value any) any {
	switch value := value.(type) {
	case float64:
		if value == math.Trunc(value) && math.Abs(value) < 1<<53 {
			return int64(value)
		}
	case []any:
		items := make([]any, len(value))
		for i, item := range value {
			items[i] = wholeNumbers(item)
		}
		return items
	case map[string]any:
		fields := make(map[string]any, len(value))
		for key, item := range value {
			fields[key] = wholeNumbers(item)
		}
		return fields
	}
	return value
}
