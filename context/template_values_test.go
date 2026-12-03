package context

import (
	"context"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = ginkgo.Describe("a context's template values", func() {
	environment := map[string]any{"environment": map[string]any{"namespace": "tenant-a"}}
	values := func(Context) (map[string]any, error) { return environment, nil }

	ginkgo.It("answers nothing when the context has none", func() {
		Expect(NewContext(context.Background()).TemplateValues()).To(BeNil())
	})

	ginkgo.It("answers the host's values", func() {
		Expect(NewContext(context.Background()).WithTemplateValues(values).TemplateValues()).To(Equal(environment))
	})

	ginkgo.It("survives Wrap onto a caller's context", func() {
		base := NewContext(context.Background()).WithTemplateValues(values)
		Expect(base.Wrap(context.Background()).TemplateValues()).To(Equal(environment))
	})
})
