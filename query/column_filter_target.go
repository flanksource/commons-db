package query

import (
	"fmt"
	"slices"
	"strings"
)

// columnFilterTarget infers the backend selection a column filters through, and
// reports whether the profile declared it outright. A declared target is taken
// as written; an inferred one still passes through the provider's own naming.
//
// A column whose value is computed resolves to nothing and is silently left
// unfilterable: the value exists only after the row was read, so there is no
// backend field to push the selection down to, and an author who wants one says
// so with filter.field. That covers a CEL expression which is not a plain row
// lookup, and a JSONPath which selects rather than addresses — see
// FilterTargetForJSONPath, which reaches the literal-key-chain paths and the
// key-equality paths a tag list is read with.
func columnFilterTarget(column ColumnDef) (target JSONPathFilterTarget, declared bool, ok bool, err error) {
	if column.Filter != nil {
		if field := strings.TrimSpace(column.Filter.Field); field != "" {
			return JSONPathFilterTarget{Field: field}, true, true, nil
		}
	}
	if column.JSONPath != "" {
		if target, ok := FilterTargetForJSONPath(column.JSONPath, column.Source); ok {
			return target, false, true, nil
		}
		return JSONPathFilterTarget{}, false, false, nil
	}
	if column.Source != "" {
		return JSONPathFilterTarget{Field: column.Source}, false, true, nil
	}
	expression := strings.TrimSpace(column.CEL)
	if expression == "" {
		if column.Name == "" {
			return JSONPathFilterTarget{}, false, false, fmt.Errorf("column filter requires a name or an explicit filter field")
		}
		return JSONPathFilterTarget{Field: column.Name}, false, true, nil
	}
	if matches := directCELField.FindStringSubmatch(expression); len(matches) == 2 {
		return JSONPathFilterTarget{Field: matches[1]}, false, true, nil
	}
	if matches := indexedCELField.FindStringSubmatch(expression); len(matches) == 2 {
		return JSONPathFilterTarget{Field: matches[1]}, false, true, nil
	}
	return JSONPathFilterTarget{}, false, false, nil
}

// columnTarget is a column's backend selection once it has been inferred,
// translated through the provider's row pre-processing, and scoped to its
// container.
type columnTarget struct {
	Target   JSONPathFilterTarget
	Declared bool
	Nested   string
	Where    map[string]string
}

// resolveColumnTarget settles the backend selection a column addresses.
//
// It is shared by the filter binding and the sort binding so the two can never
// disagree about which field a column means — ordering by a field the filter
// would have called something else is the kind of divergence that only shows up
// as rows in the wrong order.
//
// ok is false when the column addresses nothing. unfilterable is the provider's
// reason when its row path exists only after pre-processing; the caller decides
// whether that is an error, because only a filter can have been asked for.
func resolveColumnTarget(profile Profile, column ColumnDef) (resolved columnTarget, ok bool, unfilterable string, err error) {
	target, declared, ok, err := columnFilterTarget(column)
	if err != nil || !ok {
		return columnTarget{}, false, "", err
	}
	known := ""
	if !declared {
		translated, err := translateColumnTarget(profile, target)
		if err != nil {
			return columnTarget{}, false, "", err
		}
		if translated.Unfilterable != "" {
			return columnTarget{}, false, translated.Unfilterable, nil
		}
		target, known = translated.Target, translated.Nested
	}
	nested, where, nestable, err := resolveColumnNesting(column, target, known)
	if err != nil || !nestable {
		return columnTarget{}, false, "", err
	}
	return columnTarget{Target: target, Declared: declared, Nested: nested, Where: where}, true, "", nil
}

// resolveBackendField settles the backend field a resolved target names.
//
// A declared field is an author's claim and is reported as an error when the
// backend cannot name it; an inferred one simply yields nothing, because a
// profile that renders perfectly well should not fail over a field nobody asked
// to address.
func resolveBackendField(profile Profile, column ColumnDef, request columnTarget) (string, bool, error) {
	field, nested := request.Target.Field, request.Nested
	if request.Declared {
		if err := validateSQLFilterField(profile.Provider.Type, fmt.Sprintf("column %q", column.Name), field); err != nil {
			return "", false, err
		}
	} else {
		if field == "" {
			return "", false, nil
		}
		if validateSQLFilterField(profile.Provider.Type, "", field) != nil {
			return "", false, nil
		}
	}
	if err := validateNestedField(column.Name, field, nested); err != nil {
		return "", false, err
	}
	return field, true, nil
}

// resolveColumnNesting settles which container a column's selection is compiled
// inside, and the constants that address one entry of it.
//
// The container is the author's to declare, or the provider's when its own
// pre-processing defines it (known). A path that steps through a key equality
// knows an entry is being picked, but not whether the index maps that container
// as `nested` — and only inside a nested mapping do the key and the value have
// to come from the same entry. So a picked entry with no declared or known
// `nested` yields no filter at all, rather than a pair of clauses that would be
// ANDed across the whole document and match a document carrying the key on one
// entry and the value on another.
func resolveColumnNesting(column ColumnDef, target JSONPathFilterTarget, known string) (nested string, where map[string]string, ok bool, err error) {
	if column.Filter != nil {
		nested = strings.TrimSpace(column.Filter.Nested)
		where = column.Filter.Where
	}
	if nested == "" {
		nested = known
	}
	if len(target.Where) == 0 {
		return nested, where, true, nil
	}
	if nested == "" {
		return "", nil, false, nil
	}
	if nested != target.Container {
		return "", nil, false, fmt.Errorf(
			"column %q filter declares nested %q but its jsonpath picks an entry of %q",
			column.Name, nested, target.Container)
	}
	if len(where) > 0 {
		// The path already says which entry it reads. A second answer beside it is
		// two selections wearing one name, and only one of them could be applied.
		return "", nil, false, fmt.Errorf(
			"column %q filter sets where, but its jsonpath already pins %s",
			column.Name, strings.Join(sortedFieldNames(target.Where), ", "))
	}
	return nested, target.Where, true, nil
}

// validateNestedField rejects a resolved field that its declared container does
// not hold. An inferred field is checked here rather than in ColumnFilterDef
// because it is not known until the column has been read.
func validateNestedField(column, field, nested string) error {
	if nested == "" || underNested(field, nested) {
		return nil
	}
	return fmt.Errorf("column %q filter field %q is not inside nested %q", column, field, nested)
}

// validateNestedProvider refuses a container on a backend with no notion of one.
// A SQL result is rows of columns; there is no entry inside a row for a
// selection to be scoped to, so a declaration of one is a mistake to report
// rather than a hint to drop.
func validateNestedProvider(providerType, owner, nested string) error {
	if nested == "" {
		return nil
	}
	if SupportsNestedFilters(providerType) {
		return nil
	}
	return fmt.Errorf("%s declares nested %q, which provider %q has no equivalent of", owner, nested, providerType)
}

// SupportsNestedFilters reports whether a provider type can scope a selection to
// one entry of a repeated field. It is the document stores: `nested` is their
// mapping, and their query language is the only one here with a clause for it.
func SupportsNestedFilters(providerType string) bool {
	switch providerType {
	case "opensearch", "opentelemetry":
		return true
	default:
		return false
	}
}

func sortedFieldNames(where map[string]string) []string {
	names := make([]string, 0, len(where))
	for name := range where {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
