package processor

import (
	"fmt"
	"sort"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
)

// Reconciliation status values written to the ReconStatusColumn.
const (
	ReconAdded     = "added"
	ReconRemoved   = "removed"
	ReconChanged   = "changed"
	ReconUnchanged = "unchanged"

	// ReconStatusColumn holds the per-row reconciliation status.
	ReconStatusColumn = "_recon_status"

	// ReconChangesColumn holds a map of changed columns -> {from,to} for
	// rows with status "changed".
	ReconChangesColumn = "_recon_changes"
)

// ReconOptions configures a reconciliation.
type ReconOptions struct {
	// Key is the set of columns that uniquely identify a row across both sets.
	// Mutually exclusive with KeyCEL.
	Key []string

	// KeyCEL derives the identity from an expression instead of column values,
	// for the cases where the identity is nested or computed. Mutually exclusive
	// with Key.
	KeyCEL string

	// Compare restricts which columns are compared for the "changed" status.
	// When empty, all non-key columns present in either row are compared.
	Compare []string
}

// Recon reconciles a target result set against a baseline, keyed by opts.Key.
// Each returned row is the target row (or the baseline row, for removals) plus a
// ReconStatusColumn of added/removed/changed/unchanged. Changed rows also carry
// a ReconChangesColumn mapping each differing column to {from, to}.
//
// This is a snapshot diff of one schema against itself. To join two *different*
// profiles on a shared identity and report presence and latency, use
// query.Reconcile instead.
//
// Pure logic — no database required.
func Recon(ctx context.Context, baseline, target []query.Row, opts ReconOptions) ([]query.Row, error) {
	keyOf, err := query.KeySpec{Columns: opts.Key, CEL: opts.KeyCEL}.Resolver(ctx)
	if err != nil {
		return nil, fmt.Errorf("recon: %w", err)
	}

	baseIndex, err := indexByKey(baseline, keyOf)
	if err != nil {
		return nil, fmt.Errorf("recon: baseline: %w", err)
	}
	targetIndex, err := indexByKey(target, keyOf)
	if err != nil {
		return nil, fmt.Errorf("recon: target: %w", err)
	}

	out := make([]query.Row, 0, len(target))

	// Walk target rows in order: added, changed, or unchanged.
	for _, trow := range target {
		key, err := keyOf(trow)
		if err != nil {
			return nil, fmt.Errorf("recon: target: %w", err)
		}
		brow, existed := baseIndex[key]
		if !existed {
			out = append(out, withStatus(trow, ReconAdded))
			continue
		}

		changes := diff(brow, trow, opts)
		if len(changes) == 0 {
			out = append(out, withStatus(trow, ReconUnchanged))
			continue
		}

		row := withStatus(trow, ReconChanged)
		row[ReconChangesColumn] = changes
		out = append(out, row)
	}

	// Walk baseline rows in order: anything not in target is removed.
	for _, brow := range baseline {
		key, err := keyOf(brow)
		if err != nil {
			return nil, fmt.Errorf("recon: baseline: %w", err)
		}
		if _, stillPresent := targetIndex[key]; !stillPresent {
			out = append(out, withStatus(brow, ReconRemoved))
		}
	}

	return out, nil
}

// compareColumns returns the columns to compare: the explicit Compare list, or
// the union of non-key columns across both rows.
func compareColumns(base, target query.Row, opts ReconOptions) []string {
	if len(opts.Compare) > 0 {
		return opts.Compare
	}

	keySet := map[string]bool{}
	for _, k := range opts.Key {
		keySet[k] = true
	}

	colSet := map[string]bool{}
	for k := range base {
		colSet[k] = true
	}
	for k := range target {
		colSet[k] = true
	}

	cols := make([]string, 0, len(colSet))
	for k := range colSet {
		if !keySet[k] {
			cols = append(cols, k)
		}
	}
	sort.Strings(cols)
	return cols
}

func diff(base, target query.Row, opts ReconOptions) map[string]any {
	changes := map[string]any{}
	for _, col := range compareColumns(base, target, opts) {
		if !equalValues(base[col], target[col]) {
			changes[col] = map[string]any{"from": base[col], "to": target[col]}
		}
	}
	return changes
}

func equalValues(a, b any) bool {
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

func indexByKey(rows []query.Row, keyOf query.KeyFunc) (map[string]query.Row, error) {
	idx := make(map[string]query.Row, len(rows))
	for _, row := range rows {
		key, err := keyOf(row)
		if err != nil {
			return nil, err
		}
		idx[key] = row
	}
	return idx, nil
}

// withStatus returns a shallow copy of row with the reconciliation status set.
func withStatus(row query.Row, status string) query.Row {
	out := make(query.Row, len(row))
	for k, v := range row {
		out[k] = v
	}
	out[ReconStatusColumn] = status
	return out
}

// --- Processor wrappers -----------------------------------------------------

func init() {
	query.RegisterProcessor(&mergeProcessor{})
	query.RegisterProcessor(&reconProcessor{})
}

type mergeProcessor struct{}

func (mergeProcessor) Type() string { return "sqlite.merge" }

func (mergeProcessor) ConfigSchema() map[string]any {
	sql := stringField("SQL", "Join or aggregation run across the loaded tables", 0)
	sql["format"] = "textarea"
	sql["x-col-span"] = "full"
	return configSchema(mergeConfig{}, "SQLite merge",
		"Loads the result into an in-memory SQLite table and replaces it with the rows a SQL query returns.",
		map[string]any{
			"sql": sql,
			"as":  stringField("Table", "Name the result is loaded as; blank loads it as main", 1),
			"with": map[string]any{
				"type": "object", "title": "With", "x-clicky-order": 2, "x-col-span": "full",
				"description":          "Additional named tables of inline rows to join against",
				"additionalProperties": rowsField(),
			},
		})
}

func rowsField() map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "object"}}
}

type mergeConfig struct {
	// SQL is the join/aggregation query run across the loaded tables.
	SQL string `json:"sql"`

	// As names the table the input Result is loaded as (default "main").
	As string `json:"as"`

	// With supplies additional named tables (inline rows) to join against.
	With map[string][]query.Row `json:"with"`
}

func (mergeProcessor) Process(ctx context.Context, spec query.ProcessorSpec, in *query.Result) (*query.Result, error) {
	cfg, err := query.DecodeOptions[mergeConfig](spec.Config)
	if err != nil {
		return nil, err
	}
	if cfg.As == "" {
		cfg.As = "main"
	}

	sets := []ResultSet{{Name: cfg.As, Rows: in.Rows}}
	for name, rows := range cfg.With {
		sets = append(sets, ResultSet{Name: name, Rows: rows})
	}

	merged, err := Merge(ctx, cfg.SQL, sets...)
	if err != nil {
		return nil, err
	}

	return &query.Result{Profile: in.Profile, Rows: merged, Context: in.Context}, nil
}

type reconProcessor struct{}

func (reconProcessor) Type() string { return "sqlite.recon" }

func (reconProcessor) ConfigSchema() map[string]any {
	baseline := rowsField()
	baseline["title"] = "Baseline"
	baseline["description"] = "Rows the result is reconciled against"
	baseline["x-clicky-order"] = 3
	baseline["x-col-span"] = "full"
	return configSchema(reconConfig{}, "Reconcile against a baseline",
		"Marks each row added, removed, changed or unchanged against a baseline, matched by key.",
		map[string]any{
			"key":      columnsField("Key", "Columns identifying a row across both sets; exclusive with key CEL", 0),
			"keyCel":   celField("Key CEL", "Expression deriving a row's identity; exclusive with key", query.ScopeRow, 1),
			"compare":  columnsField("Compare", "Columns compared for a change; blank compares every non-key column", 2),
			"baseline": baseline,
		})
}

type reconConfig struct {
	Key      []string    `json:"key"`
	KeyCEL   string      `json:"keyCel"`
	Compare  []string    `json:"compare"`
	Baseline []query.Row `json:"baseline"`
}

func (reconProcessor) Process(ctx context.Context, spec query.ProcessorSpec, in *query.Result) (*query.Result, error) {
	cfg, err := query.DecodeOptions[reconConfig](spec.Config)
	if err != nil {
		return nil, err
	}

	rows, err := Recon(ctx, cfg.Baseline, in.Rows, ReconOptions{Key: cfg.Key, KeyCEL: cfg.KeyCEL, Compare: cfg.Compare})
	if err != nil {
		return nil, err
	}

	return &query.Result{Profile: in.Profile, Rows: rows, Context: in.Context}, nil
}
