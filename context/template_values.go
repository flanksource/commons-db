package context

// TemplateValues answers the host values a profile's param defaults are
// rendered against, e.g. {"environment": {"namespace": "tenant-a"}}. Like
// ConnectionDefaults it takes the context, so a host that serves several
// environments answers each request with its own.
type TemplateValues func(ctx Context) (map[string]any, error)

type templateValuesKey struct{}

// WithTemplateValues sets the host values param defaults render against.
func (k Context) WithTemplateValues(values TemplateValues) Context {
	if values == nil {
		panic("template values are required")
	}
	return k.WithValue(templateValuesKey{}, values)
}

// TemplateValues is the host values the context carries, or nil when it
// carries none.
func (k Context) TemplateValues() (map[string]any, error) {
	values, _ := k.Value(templateValuesKey{}).(TemplateValues)
	if values == nil {
		return nil, nil
	}
	return values(k)
}
