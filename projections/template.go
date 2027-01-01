package projections

import (
	"context"
	"maps"
	"text/template"

	"github.com/flanksource/gomplate/v4"
)

// parseProjectionTemplate parses a Go template with gomplate's functions, and funcs over them.
func parseProjectionTemplate(name, text string, funcs template.FuncMap) (*template.Template, error) {
	available := template.FuncMap(gomplate.CreateFuncs(context.Background()))
	// gomplate's slice builds a list; templates here have always had Go's, which cuts a string.
	delete(available, "slice")
	maps.Copy(available, funcs)
	return template.New(name).Option("missingkey=error").Funcs(available).Parse(text)
}
