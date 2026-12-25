//go:build !wasm

package context

import (
	"fmt"
	"strconv"

	"cel.dev/cel-go/cel"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons/collections"
	"github.com/flanksource/gomplate/v4"
)

var CelEnvFuncs = make(map[string]func(Context) cel.EnvOption)
var TemplateFuncs = make(map[string]func(Context) any)

func (k Context) RunTemplate(t gomplate.Template, env map[string]any) (string, error) {
	for _, f := range CelEnvFuncs {
		t.CelEnvs = append(t.CelEnvs, f(k))
	}
	if t.Functions == nil {
		t.Functions = make(map[string]any)
	}
	for name, v := range TemplateFuncs {
		t.Functions[name] = v(k)
	}

	if t.Template != "" {
		// For go templates, we try both [{{}}, $()] delimiters by default if no explicit delimiters are provided
		delimSets := []gomplate.Delims{
			{Left: "{{", Right: "}}"},
			{Left: "$(", Right: ")"},
		}

		if t.LeftDelim != "" || t.RightDelim != "" {
			delimSets = []gomplate.Delims{
				{Left: t.LeftDelim, Right: t.RightDelim},
			}
		}

		for _, delimSet := range delimSets {
			t.LeftDelim = delimSet.Left
			t.RightDelim = delimSet.Right

			val, err := gomplate.RunTemplateContext(k.Context, env, t)
			if err != nil {
				return "", k.Oops().With("template", t.String(), "environment", env).Wrap(err)
			}
			t.Template = val
		}

		return t.Template, nil
	}

	val, err := gomplate.RunTemplateContext(k.Context, env, t)
	if err != nil {
		return "", k.Oops().With("template", t.String(), "environment", env).Wrap(err)
	}

	return val, nil
}

func (k Context) RunTemplateBool(t gomplate.Template, env map[string]any) (bool, error) {
	output, err := k.RunTemplate(t, env)
	if err != nil {
		return false, err
	}

	result, err := strconv.ParseBool(output)
	if err != nil {
		return false, fmt.Errorf("failed to parse template output (%s) as bool: %w", output, err)
	}

	return result, nil
}

func (k Context) NewStructTemplater(vals map[string]any, requiredTag string, funcs map[string]any) gomplate.StructTemplater {
	tfuncs := make(map[string]any)
	for key, f := range TemplateFuncs {
		tfuncs[key] = f(k)
	}

	return gomplate.StructTemplater{
		Context:        k.Context,
		Values:         vals,
		ValueFunctions: true,
		Funcs:          collections.MergeMap(tfuncs, funcs),
		RequiredTag:    requiredTag,
		DelimSets: []gomplate.Delims{
			{Left: "{{", Right: "}}"},
			{Left: "$(", Right: ")"},
		},
	}
}

// templateConnection renders the connection's templated fields against data.
func templateConnection(connection *models.Connection, data map[string]any) error {
	templater := gomplate.StructTemplater{
		Values: data,
		// access go values in template requires prefix everything with .
		// to support $(username) instead of $(.username) we add a function for each var
		ValueFunctions: true,
		DelimSets: []gomplate.Delims{
			{Left: "{{", Right: "}}"},
			{Left: "$(", Right: ")"},
		},
		RequiredTag: "template",
	}
	return templater.Walk(connection)
}
