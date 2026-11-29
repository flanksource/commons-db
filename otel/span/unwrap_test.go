package span

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unwrap", func() {
	It("turns key/value lists into objects and decodes JSON-encoded fields, top-level or nested", func() {
		document := map[string]any{
			"tags":       `[{"key":"http.method","type":"string","value":"GET"},{"key":"retries","type":"int64","value":2}]`,
			"process":    map[string]any{"tags": []any{map[string]any{"key": "host.name", "value": "node-1"}}},
			"references": `[{"refType":"CHILD_OF","spanID":"p"}]`,
		}
		Expect(Unwrap(document, []UnwrapRule{
			{Field: "tags", As: UnwrapKeyValues},
			{Field: "process.tags", As: UnwrapKeyValues},
			{Field: "references", As: UnwrapJSON},
		})).To(Succeed())
		Expect(document).To(Equal(map[string]any{
			"tags":       map[string]any{"http.method": "GET", "retries": float64(2)},
			"process":    map[string]any{"tags": map[string]any{"host.name": "node-1"}},
			"references": []any{map[string]any{"refType": "CHILD_OF", "spanID": "p"}},
		}))
	})

	It("skips a field the document does not carry", func() {
		document := map[string]any{"spanID": "s"}
		Expect(Unwrap(document, []UnwrapRule{{Field: "tags", As: UnwrapKeyValues}})).To(Succeed())
		Expect(document).To(Equal(map[string]any{"spanID": "s"}))
	})

	It("names the field whose value is not the declared shape", func() {
		Expect(Unwrap(map[string]any{"tags": "not json"}, []UnwrapRule{{Field: "tags", As: UnwrapJSON}})).
			To(MatchError(ContainSubstring(`unwrap "tags" as json`)))
		Expect(Unwrap(map[string]any{"tags": []any{"loose"}}, []UnwrapRule{{Field: "tags", As: UnwrapKeyValues}})).
			To(MatchError(ContainSubstring(`unwrap "tags" as key_values`)))
	})

	Describe("PreviewUnwrap", func() {
		list := []any{map[string]any{"key": "host.name", "value": "node-1"}}

		It("shows each rule's field before and after, from the first document that carries it", func() {
			documents := []map[string]any{
				{"spanID": "no tags"},
				{"process": map[string]any{"tags": list}},
				{"process": map[string]any{"tags": []any{}}},
			}
			Expect(PreviewUnwrap(documents, []UnwrapRule{{Field: "process.tags", As: UnwrapKeyValues}})).To(Equal([]RulePreview{{
				Rule: UnwrapRule{Field: "process.tags", As: UnwrapKeyValues}, Status: PreviewApplied, Row: 1,
				Before: list, After: map[string]any{"host.name": "node-1"},
			}}))
		})

		It("leaves the documents it is given untouched", func() {
			documents := []map[string]any{{"process": map[string]any{"tags": list}}}
			PreviewUnwrap(documents, []UnwrapRule{{Field: "process.tags", As: UnwrapKeyValues}})
			Expect(documents).To(Equal([]map[string]any{{"process": map[string]any{"tags": list}}}))
		})

		It("reads a later rule's field from what an earlier rule produced", func() {
			documents := []map[string]any{{"payload": `{"inner":[{"key":"k","value":1}]}`}}
			previews := PreviewUnwrap(documents, []UnwrapRule{{Field: "payload", As: UnwrapJSON}, {Field: "payload.inner", As: UnwrapKeyValues}})
			Expect(previews[1].Status).To(Equal(PreviewApplied))
			Expect(previews[1].After).To(Equal(map[string]any{"k": float64(1)}))
		})

		It("carries the error Unwrap raises, verbatim, with the value that caused it", func() {
			documents := []map[string]any{{"process": map[string]any{"tags": map[string]any{"already": "an object"}}}}
			previews := PreviewUnwrap(documents, []UnwrapRule{{Field: "process.tags", As: UnwrapKeyValues}})
			Expect(previews).To(Equal([]RulePreview{{
				Rule: UnwrapRule{Field: "process.tags", As: UnwrapKeyValues}, Status: PreviewFailed, Row: 0,
				Before: map[string]any{"already": "an object"},
				Error:  `unwrap "process.tags" as key_values: expected a list of {key, value} entries, got map[string]interface {}`,
			}}))
		})

		It("says a rule matched nothing when no document carries its field", func() {
			previews := PreviewUnwrap([]map[string]any{{"a": 1}}, []UnwrapRule{{Field: "tags", As: UnwrapJSON}})
			Expect(previews).To(Equal([]RulePreview{{Rule: UnwrapRule{Field: "tags", As: UnwrapJSON}, Status: PreviewMissing}}))
		})

		It("reports an invalid rule with ValidateUnwrap's own message, without touching documents", func() {
			previews := PreviewUnwrap([]map[string]any{{"tags": "x"}}, []UnwrapRule{{Field: "tags", As: "yaml"}})
			Expect(previews).To(HaveLen(1))
			Expect(previews[0].Status).To(Equal(PreviewInvalid))
			Expect(previews[0].Error).To(ContainSubstring(`unsupported unwrap kind "yaml"`))
		})
	})

	It("refuses an unknown unwrap kind and an empty field", func() {
		Expect(ValidateUnwrap([]UnwrapRule{{Field: "tags", As: "yaml"}})).To(MatchError(ContainSubstring(`unsupported unwrap kind "yaml"`)))
		Expect(ValidateUnwrap([]UnwrapRule{{As: UnwrapJSON}})).To(MatchError(ContainSubstring("requires a field")))
	})
})
