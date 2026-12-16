package comments_test

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"

	"github.com/flanksource/commons-db/git/comments"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

var _ = Describe("Persisted JSON contracts", func() {
	It("round trips existing thread JSON and validates the versioned disk records", func() {
		raw := `{"id":"t","tenantId":"test","target":{"uri":"example://spec/a","scopeUri":"example://spec","kind":"requirement","selector":{"kind":"requirement","version":1,"id":"A"}},"author":{"kind":"user","id":"a"},"bodyMarkdown":"Review","workflowId":"human-review","status":"resolved","phase":"awaiting_outcome","version":3,"createdAt":"2026-01-10T00:00:00Z","updatedAt":"2026-01-11T00:00:00Z","messages":[{"id":"m","author":{"kind":"user","id":"a"},"bodyMarkdown":"Done","createdAt":"2026-01-10T00:00:00Z"}],"resolution":{"kind":"resolve","actor":{"kind":"user","id":"a"},"at":"2026-01-11T00:00:00Z"},"content":{"custom":["x"]}}`
		var thread comments.Comment
		Expect(json.Unmarshal([]byte(raw), &thread)).To(Succeed())
		Expect(json.Marshal(thread)).To(MatchJSON(raw))
		compiler := jsonschema.NewCompiler()
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(comments.Schema))
		Expect(err).NotTo(HaveOccurred())
		Expect(compiler.AddResource("records.json", doc)).To(Succeed())
		schema, err := compiler.Compile("records.json")
		Expect(err).NotTo(HaveOccurred())
		for _, record := range []string{raw, `{"format":"git-comments","version":1,"tenants":{}}`, `{"commentId":"t","requestId":"r","requestHash":"h"}`, `{"commentId":"t","version":3,"at":"2026-01-11T00:00:00Z"}`, `{"sequence":1,"commentId":"t","kind":"created","actor":{"id":"a","kind":"user"},"at":"2026-01-11T00:00:00Z"}`} {
			value, err := jsonschema.UnmarshalJSON(strings.NewReader(record))
			Expect(err).NotTo(HaveOccurred())
			Expect(schema.Validate(value)).To(Succeed())
		}
		Expect(schema.Validate(map[string]any{"bodyMarkdown": "incomplete"})).To(HaveOccurred())
	})
	It("keeps the storage module independent of Gavel", func() {
		data, err := os.ReadFile("go.mod")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("github.com/flanksource/gavel"))
	})
})
