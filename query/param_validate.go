package query

import (
	"fmt"
	"strings"
)

// validateParams rejects param declarations that cannot behave as written.
func (p Profile) validateParams() error {
	seen := make(map[string]bool, len(p.Params))
	for _, param := range p.Params {
		if strings.TrimSpace(param.Name) == "" {
			return fmt.Errorf("profile %q declares a param with no name", p.Name)
		}
		if seen[param.Name] {
			return fmt.Errorf("profile %q declares param %q twice", p.Name, param.Name)
		}
		seen[param.Name] = true

		if strings.HasPrefix(param.Name, ColumnFilterPrefix) {
			return fmt.Errorf(
				"profile %q param %q must not use the %q prefix reserved for column filters",
				p.Name, param.Name, ColumnFilterPrefix)
		}
		if param.Type == ParamTypeIdentifier && !supportsSQLIdentifiers(p.Provider.Type) {
			return fmt.Errorf(
				"profile %q param %q type identifier is only supported by SQL providers, not %q",
				p.Name, param.Name, p.Provider.Type)
		}

		if param.Hidden && param.Default == nil {
			return fmt.Errorf("profile %q param %q is hidden, so it needs a default: no caller can set it", p.Name, param.Name)
		}
		if err := p.validateParamField(param); err != nil {
			return err
		}
		if err := p.validateParamOptions(param); err != nil {
			return err
		}
	}
	return nil
}

// supportsSQLIdentifiers reports whether a provider type runs SQL over a result
// whose columns a filter, a keyset and a time window name: the registry keys
// the sql provider registers under, and "recordstore", the record result
// provider (recordstore/recordresults) that reads a sqlite index through it.
func supportsSQLIdentifiers(providerType string) bool {
	switch providerType {
	case "sql", "postgres", "mysql", "sqlserver", "clickhouse", "sqlite", "recordstore":
		return true
	default:
		return false
	}
}

func (p Profile) validateParamField(param ParamDef) error {
	if (param.Type == ParamTypeList || param.Type == ParamTypeLabels) && param.Role != "" && param.Role != ParamRoleFilter {
		return fmt.Errorf(
			"profile %q param %q is a list, which cannot take the %q role", p.Name, param.Name, param.Role)
	}
	if param.Type == ParamTypeLabels {
		if p.Provider.Type != "k8s" {
			return fmt.Errorf("profile %q param %q type labels is only supported by provider \"k8s\"", p.Name, param.Name)
		}
		if !strings.HasPrefix(param.Field, "labels.") || strings.TrimPrefix(param.Field, "labels.") == "" {
			return fmt.Errorf("profile %q param %q type labels requires field labels.<key>", p.Name, param.Name)
		}
	}
	if param.Field == "" {
		return nil
	}
	if param.IsTimeRange() {
		return p.validateTimeParamField(param)
	}
	if param.Type != ParamTypeList && param.Type != ParamTypeLabels {
		return fmt.Errorf(
			"profile %q param %q sets field but is type %q; only a list parameter binds to a backend field",
			p.Name, param.Name, param.Type)
	}
	if !SupportsNativeFilters(p.Provider.Type) {
		return fmt.Errorf(
			"profile %q param %q declares field %q, but provider %q applies no native filters, so an excluded value would be silently dropped",
			p.Name, param.Name, param.Field, p.Provider.Type)
	}
	// A param's field is always written by the author, never inferred, so an
	// unusable one is always worth refusing.
	if err := validateSQLFilterField(p.Provider.Type, fmt.Sprintf("profile %q param %q", p.Name, param.Name), param.Field); err != nil {
		return err
	}
	return nil
}

// validateTimeParamField accepts a field on a time-from/time-to param only where
// it compiles to a range over one result column: a SQL provider. Every other
// provider that honours the time roles folds the pair into its own native
// construct, where a field would bound the window twice.
func (p Profile) validateTimeParamField(param ParamDef) error {
	owner := fmt.Sprintf("profile %q param %q", p.Name, param.Name)
	if !supportsSQLIdentifiers(p.Provider.Type) {
		return fmt.Errorf("%s binds its %s role to field %q, which only a SQL provider applies, not %q",
			owner, param.Role, param.Field, p.Provider.Type)
	}
	if param.Type != ParamTypeDateTime && param.Type != ParamTypeDate {
		return fmt.Errorf("%s binds its %s role to field %q, so it must be a datetime or date, not %q",
			owner, param.Role, param.Field, param.Type)
	}
	return validateSQLFilterField(p.Provider.Type, owner, param.Field)
}

// validateParamOptions rejects static options that cannot survive the
// comma-joined, "!"-excludes wire form a selection travels in.
func (p Profile) validateParamOptions(param ParamDef) error {
	if param.Type != ParamTypeList && param.Type != ParamTypeLabels {
		return nil
	}
	if err := validateFilterOptions(param.Options); err != nil {
		return fmt.Errorf("profile %q param %q: %w", p.Name, param.Name, err)
	}
	return nil
}
