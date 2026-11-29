package span

import (
	"fmt"
	"strings"
)

// UnwrapKind is how a span document field is unwrapped before normalization.
type UnwrapKind string

const (
	// UnwrapKeyValues turns a list of {key, value} entries — Jaeger's tags, an
	// OTLP attribute list, either one JSON-encoded — into an object keyed by key.
	UnwrapKeyValues UnwrapKind = "key_values"
	// UnwrapJSON decodes a field holding JSON text into the value it encodes.
	UnwrapJSON UnwrapKind = "json"
)

// UnwrapRule names one document field and how to unwrap it. Field is a
// top-level key, or a dotted path into nested objects.
type UnwrapRule struct {
	Field string     `json:"field" yaml:"field"`
	As    UnwrapKind `json:"as" yaml:"as"`
}

// ValidateUnwrap refuses a rule without a field or with a kind Unwrap does not know.
func ValidateUnwrap(rules []UnwrapRule) error {
	for _, rule := range rules {
		if strings.TrimSpace(rule.Field) == "" {
			return fmt.Errorf("unwrap rule requires a field")
		}
		if rule.As != UnwrapKeyValues && rule.As != UnwrapJSON {
			return fmt.Errorf("unwrap %q: unsupported unwrap kind %q (want %q or %q)", rule.Field, rule.As, UnwrapKeyValues, UnwrapJSON)
		}
	}
	return nil
}

// Unwrap rewrites each rule's field in place. A field the document does not
// carry is skipped — on a scan, a span without it is ordinary — while a field
// holding something other than the declared shape is an error naming it.
func Unwrap(document map[string]any, rules []UnwrapRule) error {
	if err := ValidateUnwrap(rules); err != nil {
		return err
	}
	for _, rule := range rules {
		holder, key := fieldHolder(document, rule.Field)
		if holder == nil {
			continue
		}
		value, exists := holder[key]
		if !exists || value == nil {
			continue
		}
		unwrapped, err := unwrapValue(value, rule.As)
		if err != nil {
			return fmt.Errorf("unwrap %q as %s: %w", rule.Field, rule.As, err)
		}
		holder[key] = unwrapped
	}
	return nil
}

// fieldHolder finds the object holding a field: the document itself for a
// literal top-level key (dotted names included), else the nested object the
// dotted path walks to.
func fieldHolder(document map[string]any, field string) (map[string]any, string) {
	if _, ok := document[field]; ok {
		return document, field
	}
	parts := strings.Split(field, ".")
	current := document
	for _, part := range parts[:len(parts)-1] {
		next, ok := current[part].(map[string]any)
		if !ok {
			return nil, ""
		}
		current = next
	}
	return current, parts[len(parts)-1]
}

func unwrapValue(value any, kind UnwrapKind) (any, error) {
	decoded, err := collection(value)
	if err != nil {
		return nil, err
	}
	if kind == UnwrapJSON {
		return decoded, nil
	}
	entries, ok := decoded.([]any)
	if !ok {
		return nil, fmt.Errorf("expected a list of {key, value} entries, got %T", decoded)
	}
	object := make(map[string]any, len(entries))
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("entry must be an object, got %T", raw)
		}
		key, ok := entry["key"].(string)
		if !ok || key == "" {
			return nil, fmt.Errorf("entry requires a key")
		}
		if object[key], err = tagValue(entry); err != nil {
			return nil, fmt.Errorf("entry %q: %w", key, err)
		}
	}
	return object, nil
}
