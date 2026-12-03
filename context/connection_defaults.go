package context

// ConnectionDefaults answers the connection reference a provider of the given
// type runs against when its profile names none, or "" when the host has no
// default for it. Like ConnectionResolver it takes the context, so a host that
// serves several environments answers each request with its own.
type ConnectionDefaults func(ctx Context, providerType string) (string, error)

type connectionDefaultsKey struct{}

// WithConnectionDefaults sets the defaults a profile with no connection of its
// own runs against.
func (k Context) WithConnectionDefaults(defaults ConnectionDefaults) Context {
	if defaults == nil {
		panic("connection defaults are required")
	}
	return k.WithValue(connectionDefaultsKey{}, defaults)
}

// DefaultConnection is the connection reference the context's defaults give a
// provider of providerType, or "" when the context has none for it.
func (k Context) DefaultConnection(providerType string) (string, error) {
	defaults, _ := k.Value(connectionDefaultsKey{}).(ConnectionDefaults)
	if defaults == nil {
		return "", nil
	}
	return defaults(k, providerType)
}
