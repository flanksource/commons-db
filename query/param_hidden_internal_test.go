package query

import (
	"time"

	"github.com/flanksource/commons-db/context"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a param the host sets through a templated default", func() {
	const hostNamespace = "tenant-a"
	namespace := ParamDef{Name: "namespace", Hidden: true, Required: true, Default: "{{ environment.namespace }}"}
	hosted := func(environment map[string]any) context.Context {
		return context.New().WithTemplateValues(func(context.Context) (map[string]any, error) {
			return map[string]any{"environment": environment}, nil
		})
	}

	It("resolves to the host's value", func() {
		resolved, _, err := resolveParams(hosted(map[string]any{"namespace": hostNamespace}), []ParamDef{namespace}, nil, time.Now())
		Expect(err).ToNot(HaveOccurred())
		Expect(resolved).To(Equal(map[string]any{"namespace": hostNamespace}))
	})

	It("refuses a supplied value", func() {
		_, _, err := resolveParams(hosted(map[string]any{"namespace": hostNamespace}), []ParamDef{namespace}, map[string]any{"namespace": "tenant-b"}, time.Now())
		Expect(err).To(MatchError(ContainSubstring(`param "namespace" is set by the host`)))
	})

	DescribeTable("fails a required param whose host value is",
		func(environment map[string]any) {
			_, _, err := resolveParams(hosted(environment), []ParamDef{namespace}, nil, time.Now())
			Expect(err).To(MatchError(ContainSubstring(`param "namespace" is required`)))
		},
		Entry("empty", map[string]any{"namespace": ""}),
		Entry("missing", map[string]any{}),
	)

	It("fails when the host sets no template values at all", func() {
		_, _, err := resolveParams(context.New(), []ParamDef{namespace}, nil, time.Now())
		Expect(err).To(MatchError(ContainSubstring(`param "namespace" default`)))
	})

	It("keeps a literal default as written", func() {
		resolved, _, err := resolveParams(context.New(), []ParamDef{{Name: "level", Default: "info"}}, nil, time.Now())
		Expect(err).ToNot(HaveOccurred())
		Expect(resolved).To(Equal(map[string]any{"level": "info"}))
	})

	It("refuses a hidden param with no default", func() {
		profile := Profile{Name: "logs", Provider: ProviderConfig{Type: "opensearch"}, Params: []ParamDef{{Name: "namespace", Hidden: true}}}
		Expect(profile.validateParams()).To(MatchError(ContainSubstring("is hidden, so it needs a default")))
	})
})
