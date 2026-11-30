package facet

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"unicode"
)

// managedFlags are set from Request fields; an Option naming one would make the
// invocation ambiguous.
var managedFlags = map[string]bool{"data": true, "output": true, "runtime": true}

// cliFlags renders Runtime and Options as facet CLI flags, Options sorted by
// key: true is a bare flag, false is omitted, a slice repeats the flag.
func cliFlags(req Request) ([]string, error) {
	var flags []string
	if req.Runtime != "" {
		flags = append(flags, "--runtime", req.Runtime)
	}
	keys := make([]string, 0, len(req.Options))
	for key := range req.Options {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		name := kebabCase(key)
		if managedFlags[name] {
			return nil, fmt.Errorf("facet: option %q is set from the request, not Options", key)
		}
		rendered, err := optionFlag("--"+name, req.Options[key])
		if err != nil {
			return nil, fmt.Errorf("facet: option %q: %w", key, err)
		}
		flags = append(flags, rendered...)
	}
	return flags, nil
}

func optionFlag(flag string, value any) ([]string, error) {
	if value == nil {
		return nil, fmt.Errorf("nil value")
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Bool:
		if v.Bool() {
			return []string{flag}, nil
		}
		return nil, nil
	case reflect.Slice, reflect.Array:
		var flags []string
		for i := range v.Len() {
			item, err := scalar(v.Index(i))
			if err != nil {
				return nil, err
			}
			flags = append(flags, flag, item)
		}
		return flags, nil
	}
	item, err := scalar(v)
	if err != nil {
		return nil, err
	}
	return []string{flag, item}, nil
}

func scalar(v reflect.Value) (string, error) {
	if v.Kind() == reflect.Interface {
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return fmt.Sprint(v.Interface()), nil
	}
	return "", fmt.Errorf("unsupported value of kind %s, expected a string, number, bool or list of them", v.Kind())
}

// kebabCase turns fontSize, font_size and CSSScope into font-size and css-scope.
func kebabCase(key string) string {
	runes := []rune(key)
	var out strings.Builder
	for i, r := range runes {
		if r == '_' {
			out.WriteRune('-')
			continue
		}
		if unicode.IsUpper(r) && i > 0 && boundary(runes, i) {
			out.WriteRune('-')
		}
		out.WriteRune(unicode.ToLower(r))
	}
	return out.String()
}

// boundary reports whether the upper-case rune at i starts a new word: after a
// lower-case letter or digit, or as the last capital of an acronym (the S in
// CSSScope).
func boundary(runes []rune, i int) bool {
	prev := runes[i-1]
	if prev == '_' || prev == '-' {
		return false
	}
	if unicode.IsLower(prev) || unicode.IsDigit(prev) {
		return true
	}
	return i+1 < len(runes) && unicode.IsLower(runes[i+1])
}
