package context

import (
	"context"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = ginkgo.Describe("a context's connection defaults", func() {
	const reference = "connection://env/logs"
	defaults := func(_ Context, providerType string) (string, error) {
		if providerType == "k8s" {
			return reference, nil
		}
		return "", nil
	}

	ginkgo.It("answers nothing when the context has none", func() {
		Expect(NewContext(context.Background()).DefaultConnection("k8s")).To(BeEmpty())
	})

	ginkgo.It("answers the default for a provider type and nothing for another", func() {
		ctx := NewContext(context.Background()).WithConnectionDefaults(defaults)
		Expect(ctx.DefaultConnection("k8s")).To(Equal(reference))
		Expect(ctx.DefaultConnection("sql")).To(BeEmpty())
	})

	ginkgo.It("survives Wrap onto a caller's context", func() {
		base := NewContext(context.Background()).WithConnectionDefaults(defaults)
		Expect(base.Wrap(context.Background()).DefaultConnection("k8s")).To(Equal(reference))
	})
})
