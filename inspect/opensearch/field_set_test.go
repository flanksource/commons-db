package opensearchinspect

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("FieldSet", func() {
	fields := NewFieldSet([]Field{
		{Name: "namespace", Types: []string{"text"}, Searchable: true},
		{Name: "namespace.keyword", Types: []string{"keyword"}, Searchable: true, Aggregatable: true},
		{Name: "level", Types: []string{"keyword"}, Searchable: true, Aggregatable: true},
		{Name: "status", Types: []string{"long"}, Searchable: true, Aggregatable: true},
		{Name: "message", Types: []string{"text"}, Searchable: true},
		{Name: "stack", Types: []string{"text"}, Searchable: true},
		{Name: "stack.keyword", Types: []string{"keyword"}, Searchable: true},
		{Name: "mixed", Types: []string{"keyword", "text"}, Conflicting: true, Searchable: true},
		{Name: "mixed.keyword", Types: []string{"keyword"}, Searchable: true, Aggregatable: true},
	})

	DescribeTable("reads whole values from", func(name, field string, listable bool) {
		gotField, gotListable := fields.Exact(name)
		Expect([]any{gotField, gotListable}).To(Equal([]any{field, listable}))
	},
		Entry("the keyword sibling of a text field", "namespace", "namespace.keyword", true),
		Entry("a keyword field itself", "level", "level", true),
		Entry("a numeric field itself", "status", "status", true),
		Entry("an authored keyword sibling", "namespace.keyword", "namespace.keyword", true),
		Entry("the field, when .keyword was written and the field is the keyword", "level.keyword", "level", true),
		Entry("the name as written, when text has no sibling", "message", "message", false),
		Entry("the name as written, when the sibling cannot be listed", "stack", "stack", false),
		Entry("the name as written, when .keyword was written on plain text", "message.keyword", "message.keyword", true),
		Entry("the name as written, when indices disagree on its type", "mixed", "mixed", true),
		Entry("the name as written, when unmapped", "absent", "absent", true),
	)

	It("asks for both halves of each text and keyword pair", func() {
		Expect(ExactFieldNames([]string{"level.keyword", "namespace", "level"})).To(Equal(
			[]string{"level", "level.keyword", "namespace", "namespace.keyword"}))
	})

	It("leaves every name alone without a mapping", func() {
		field, listable := FieldSet(nil).Exact("namespace")
		Expect([]any{field, listable, FieldSet(nil).Analyzed("namespace")}).To(Equal([]any{"namespace", true, false}))
	})
})
