package span

// PreviewStatus is what a rule did to its field in a sample.
type PreviewStatus string

const (
	// PreviewApplied: the field was unwrapped; Before and After hold both shapes.
	PreviewApplied PreviewStatus = "applied"
	// PreviewFailed: the field holds something other than the declared shape;
	// Before is that value and Error is exactly what Unwrap raised.
	PreviewFailed PreviewStatus = "failed"
	// PreviewMissing: no sampled document carries the field.
	PreviewMissing PreviewStatus = "missing"
	// PreviewInvalid: the rule itself is refused by ValidateUnwrap.
	PreviewInvalid PreviewStatus = "invalid"
)

// RulePreview is one rule's effect on the first sampled document that carries
// its field.
type RulePreview struct {
	Rule   UnwrapRule    `json:"rule"`
	Status PreviewStatus `json:"status"`
	// Row is the index of the document the preview was read from.
	Row    int    `json:"row"`
	Before any    `json:"before,omitempty"`
	After  any    `json:"after,omitempty"`
	Error  string `json:"error,omitempty"`
}

// PreviewUnwrap runs the rules over copies of the documents, in order and
// through Unwrap itself, and reports for each rule what it did where it first
// applied. A later rule therefore reads what an earlier one produced, as it does
// when the provider reads a document; a document a rule fails on stops there,
// as a scan would stop. The documents given are not modified.
func PreviewUnwrap(documents []map[string]any, rules []UnwrapRule) []RulePreview {
	previews := make([]RulePreview, len(rules))
	for index, rule := range rules {
		previews[index] = RulePreview{Rule: rule, Status: PreviewMissing}
		if err := ValidateUnwrap([]UnwrapRule{rule}); err != nil {
			previews[index].Status, previews[index].Error = PreviewInvalid, err.Error()
		}
	}
	for row, original := range documents {
		document := cloneMap(original)
		for index, rule := range rules {
			if previews[index].Status == PreviewInvalid {
				continue
			}
			holder, key := fieldHolder(document, rule.Field)
			if holder == nil {
				continue
			}
			before, exists := holder[key]
			if !exists || before == nil {
				continue
			}
			before = cloneValue(before)
			err := Unwrap(document, []UnwrapRule{rule})
			if previews[index].Status == PreviewMissing {
				previews[index].Row, previews[index].Before = row, before
				if err != nil {
					previews[index].Status, previews[index].Error = PreviewFailed, err.Error()
				} else {
					previews[index].Status, previews[index].After = PreviewApplied, cloneValue(holder[key])
				}
			}
			if err != nil {
				break
			}
		}
	}
	return previews
}

func cloneMap(value map[string]any) map[string]any {
	clone := make(map[string]any, len(value))
	for key, item := range value {
		clone[key] = cloneValue(item)
	}
	return clone
}

func cloneValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneMap(typed)
	case []any:
		clone := make([]any, len(typed))
		for index, item := range typed {
			clone[index] = cloneValue(item)
		}
		return clone
	default:
		return value
	}
}
