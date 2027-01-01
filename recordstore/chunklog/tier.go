package chunklog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
)

// Tier is a stage rows pass through as they age. Tiers[0] is the sequencing
// tier: every compactor pass folds the interim chunks into it, giving rows
// their gseq, so it sets no After or Window. Each later tier merges the
// chunks of the one before into one chunk per Window of commit time, once that
// window ended longer than After ago.
type Tier struct {
	After  time.Duration
	Window time.Duration

	// TargetBytes splits sequencing output by approximate encoded size.
	// Later tiers require zero and write one chunk per window.
	TargetBytes int

	// Drop removes the rows a rule selects: Where, a CEL expression over the
	// row bound as `row`, and OlderThan, by the row's writer time. A dropped
	// row's gseq is left as a gap.
	Drop []recordstore.CompactRule

	// Fields keeps or drops top-level or dotted fields of the rows kept.
	Fields FieldFilter
}

// FieldFilter keeps only Keep, or removes Drop; setting both is refused.
// Paths are dotted: "raw" or "message.parts".
type FieldFilter struct {
	Keep []string
	Drop []string
}

func (f FieldFilter) empty() bool { return len(f.Keep) == 0 && len(f.Drop) == 0 }

// compiledTier is a tier ready to transform rows.
type compiledTier struct {
	Tier
	rules []compiledRule
}

type compiledRule struct {
	where     *query.RowExpr
	olderThan time.Duration
}

func validateTiers(tiers []Tier) error {
	if len(tiers) == 0 {
		return fmt.Errorf("chunklog: at least the sequencing tier is required")
	}
	if tiers[0].After != 0 || tiers[0].Window != 0 {
		return fmt.Errorf("chunklog: the sequencing tier (Tiers[0]) runs every pass and sets no After or Window")
	}
	for index, tier := range tiers {
		if len(tier.Fields.Keep) > 0 && len(tier.Fields.Drop) > 0 {
			return fmt.Errorf("chunklog: tier %d sets both Fields.Keep and Fields.Drop", index)
		}
		if tier.TargetBytes < 0 {
			return fmt.Errorf("chunklog: tier %d has a negative TargetBytes", index)
		}
		for rule, drop := range tier.Drop {
			if drop.Where == "" && drop.OlderThan == 0 {
				return fmt.Errorf("chunklog: tier %d drop rule %d selects no rows; set Where, OlderThan or both", index, rule)
			}
			if drop.OlderThan < 0 {
				return fmt.Errorf("chunklog: tier %d drop rule %d has a negative age", index, rule)
			}
		}
		if index == 0 {
			continue
		}
		if tier.TargetBytes != 0 {
			return fmt.Errorf("chunklog: only the sequencing tier supports TargetBytes, got %d on tier %d", tier.TargetBytes, index)
		}
		if tier.Window <= 0 || tier.After < 0 {
			return fmt.Errorf("chunklog: tier %d needs a positive Window and a non-negative After", index)
		}
		if index > 1 && (tier.After < tiers[index-1].After || tier.Window < tiers[index-1].Window) {
			return fmt.Errorf("chunklog: tier %d must not age sooner or merge narrower windows than tier %d", index, index-1)
		}
	}
	return nil
}

func compileTiers(ctx context.Context, tiers []Tier) ([]compiledTier, error) {
	if err := validateTiers(tiers); err != nil {
		return nil, err
	}
	out := make([]compiledTier, len(tiers))
	for index, tier := range tiers {
		out[index].Tier = tier
		for rule, drop := range tier.Drop {
			compiled := compiledRule{olderThan: drop.OlderThan}
			if drop.Where != "" {
				where, err := query.CompileRowExpr(dbcontext.NewContext(ctx), drop.Where)
				if err != nil {
					return nil, fmt.Errorf("chunklog: tier %d drop rule %d: %w", index, rule, err)
				}
				compiled.where = where
			}
			out[index].rules = append(out[index].rules, compiled)
		}
	}
	return out, nil
}

// transform applies the tier to l: false when a rule drops it, otherwise l
// with its fields filtered. The error says what could not be applied to a row,
// which is then kept as it is: one odd row must not hold up its stream.
func (t compiledTier) transform(l line, now time.Time) (line, bool, error) {
	if len(t.rules) == 0 && t.Fields.empty() {
		return l, true, nil
	}
	row, err := DecodeRow(l.Row)
	if err != nil {
		return l, true, fmt.Errorf("row %s/%d: %w", l.Node, l.Seq, err)
	}
	for _, rule := range t.rules {
		if rule.olderThan > 0 && time.Unix(0, l.TS).After(now.Add(-rule.olderThan)) {
			continue
		}
		if rule.where != nil {
			selected, err := rule.where.Bool(map[string]any{"row": CELValue(row)})
			if err != nil {
				return l, true, fmt.Errorf("row %s/%d: %w", l.Node, l.Seq, err)
			}
			if !selected {
				continue
			}
		}
		return l, false, nil
	}
	if t.Fields.empty() {
		return l, true, nil
	}
	row = t.Fields.Apply(row)
	encoded, err := json.Marshal(row)
	if err != nil {
		return l, true, fmt.Errorf("row %s/%d: %w", l.Node, l.Seq, err)
	}
	l.Row = encoded
	return l, true, nil
}

// DecodeRow decodes a row keeping numbers as json.Number, so a row whose
// fields are filtered re-encodes its numbers digit for digit.
func DecodeRow(raw json.RawMessage) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var row map[string]any
	if err := decoder.Decode(&row); err != nil {
		return nil, err
	}
	return row, nil
}

// CELValue is value with every json.Number turned into an int64 or float64,
// as CEL and sqlite take numbers.
func CELValue(value any) any {
	switch typed := value.(type) {
	case json.Number:
		if i, err := typed.Int64(); err == nil {
			return i
		}
		f, _ := typed.Float64()
		return f
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = CELValue(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = CELValue(item)
		}
		return out
	default:
		return value
	}
}

// Apply is row with the filter's fields kept or dropped; Drop edits row in
// place.
func (f FieldFilter) Apply(row map[string]any) map[string]any {
	if f.empty() {
		return row
	}
	if len(f.Drop) > 0 {
		for _, field := range f.Drop {
			dropPath(row, strings.Split(field, "."))
		}
		return row
	}
	kept := map[string]any{}
	for _, field := range f.Keep {
		keepPath(row, kept, strings.Split(field, "."))
	}
	return kept
}

func dropPath(row map[string]any, parts []string) {
	if len(parts) == 1 {
		delete(row, parts[0])
		return
	}
	if child, ok := row[parts[0]].(map[string]any); ok {
		dropPath(child, parts[1:])
	}
}

func keepPath(from, to map[string]any, parts []string) {
	value, ok := from[parts[0]]
	if !ok {
		return
	}
	if len(parts) == 1 {
		to[parts[0]] = value
		return
	}
	child, ok := value.(map[string]any)
	if !ok {
		return
	}
	target, ok := to[parts[0]].(map[string]any)
	if !ok {
		target = map[string]any{}
		to[parts[0]] = target
	}
	keepPath(child, target, parts[1:])
}
