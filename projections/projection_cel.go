package projections

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"cel.dev/cel-go/cel"
	"github.com/flanksource/gomplate/v4"
	"github.com/flanksource/gomplate/v4/celscript"
)

// Projections evaluate through gomplate, which is the expression stack the rest
// of the platform already uses: playbooks, notifications, canaries and views all
// compile against the same environment. faro used to build its own, so a
// projection author had base CEL and four local helpers while everyone else had
// strings, lists, math, regex, encoders and a fold macro. The text, int, float,
// and date conversions live in gomplate's funcs package.
// Projection templates also register summary functions for sample series.
//
// The activation is the one thing faro still owns: source, target, context and
// item, declared by gomplate from the keys of the map it is handed. A transform
// has an activation of its own: rows and context.

func compileProjectionExpression(expression string) (*gomplate.Template, error) {
	return checkProjectionExpression(expression, projectionActivation(nil, nil, nil, nil))
}

func compileProjectionTransform(expression string) (*gomplate.Template, error) {
	return checkProjectionExpression(expression, transformActivation(nil, nil))
}

func transformActivation(rows []map[string]any, projectionContext map[string]any) map[string]any {
	return map[string]any{"rows": rows, "context": projectionContext}
}

// checkProjectionExpression checks a CEL expression or CEL Script before anything runs it.
//
// gomplate compiles and caches on first evaluation, which would report a
// malformed expression in the middle of applying a projection -- after a
// network query, and possibly after another projection has already written its
// target. Compiling here keeps `faro projection verify` able to reject a
// document without making a request, and the error carries its source position.
func checkProjectionExpression(expression string, activation map[string]any) (*gomplate.Template, error) {
	template := &gomplate.Template{Expression: expression}
	script, err := celscript.Transpile(expression, slices.Collect(maps.Keys(activation)))
	if err != nil {
		return nil, err
	}
	env, err := cel.NewEnv(gomplate.CompileEnvOptions(activation, *template)...)
	if err != nil {
		return nil, err
	}
	if _, _, err := script.Compile(env); err != nil {
		return nil, err
	}
	return template, nil
}

func evalProjectionBool(template *gomplate.Template, activation map[string]any) (bool, error) {
	value, err := gomplate.RunExpression(activation, *template)
	if err != nil {
		return false, err
	}
	matched, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("expression returned %T, expected bool", value)
	}
	return matched, nil
}

func evalProjectionValue(template *gomplate.Template, activation map[string]any) (any, error) {
	return gomplate.RunExpression(activation, *template)
}

// transformProjectionRows replaces all the rows of a source with those its transform returns,
// JSON round-tripped so they carry the same value types as the rows of any source.
func transformProjectionRows(template *gomplate.Template, rows []map[string]any, projectionContext map[string]any) ([]map[string]any, error) {
	value, err := gomplate.RunExpression(transformActivation(rows, projectionContext), *template)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var payload any
	if err := json.Unmarshal(encoded, &payload); err != nil {
		return nil, err
	}
	return projectionRows(payload)
}
