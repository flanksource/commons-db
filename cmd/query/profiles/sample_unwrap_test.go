package profiles

import (
	"encoding/json"
	"net/http"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/otel/span"
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// unwrapStubProvider stands in for the OpenTelemetry provider: it hands back the
// document as the backend holds it, and applies the unwrap rules in its options
// the way the real provider does, so a request that leaves them in is seen.
type unwrapStubProvider struct{}

func (unwrapStubProvider) Type() string { return "opentelemetry" }

func (unwrapStubProvider) Execute(_ dbcontext.Context, request query.ProviderRequest) ([]query.Row, error) {
	document := map[string]any{
		"spanID":  "s1",
		"process": map[string]any{"tags": []any{map[string]any{"key": "host.name", "value": "cycle-0"}}},
	}
	if rules, ok := request.Options["unwrap"].([]any); ok {
		unwrap := make([]span.UnwrapRule, 0, len(rules))
		for _, rule := range rules {
			entry := rule.(map[string]any)
			unwrap = append(unwrap, span.UnwrapRule{Field: entry["field"].(string), As: span.UnwrapKind(entry["as"].(string))})
		}
		if err := span.Unwrap(document, unwrap); err != nil {
			return nil, err
		}
	}
	return []query.Row{document}, nil
}

var _ = Describe("Unwrap preview endpoint", func() {
	BeforeEach(func() {
		if original, err := query.GetProvider("opentelemetry"); err == nil {
			DeferCleanup(func() { query.RegisterProvider(original) })
		}
		query.RegisterProvider(unwrapStubProvider{})
	})

	It("says how many documents the rules were run over", func() {
		handler := newProfileSampleHandler("/api/v1", dbcontext.New(), nil, http.NotFoundHandler(), NewSampleStore())
		response := post(handler, "/api/v1/profile/sample/unwrap", `{"profile":{"profile":"otel","query":"{}","provider":{"type":"opentelemetry","options":{"unwrap":[{"field":"missing","as":"json"}]}}}}`)

		Expect(response.Code).To(Equal(http.StatusOK))
		Expect(response.Body.String()).To(ContainSubstring(`"sampled":1`))
		Expect(response.Body.String()).To(ContainSubstring(`"status":"missing"`))
	})

	preview := func(rules string) (int, []span.RulePreview) {
		handler := newProfileSampleHandler("/api/v1", dbcontext.New(), nil, http.NotFoundHandler(), NewSampleStore())
		response := post(handler, "/api/v1/profile/sample/unwrap", `{"profile":{"profile":"otel","query":"{}","provider":{"type":"opentelemetry","options":{"unwrap":[`+rules+`]}}}}`)
		var payload struct {
			Previews []span.RulePreview `json:"previews"`
		}
		if response.Code == http.StatusOK {
			Expect(json.Unmarshal(response.Body.Bytes(), &payload)).To(Succeed())
		}
		return response.Code, payload.Previews
	}

	It("shows the field as the backend holds it and as unwrap leaves it, though the draft's rules would unwrap it", func() {
		code, previews := preview(`{"field":"process.tags","as":"key_values"}`)

		Expect(code).To(Equal(http.StatusOK))
		Expect(previews).To(HaveLen(1))
		Expect(previews[0].Status).To(Equal(span.PreviewApplied))
		Expect(previews[0].Before).To(Equal([]any{map[string]any{"key": "host.name", "value": "cycle-0"}}))
		Expect(previews[0].After).To(Equal(map[string]any{"host.name": "cycle-0"}))
	})

	It("carries the error Unwrap raises for a field that is not the declared shape", func() {
		code, previews := preview(`{"field":"process","as":"key_values"}`)

		Expect(code).To(Equal(http.StatusOK))
		Expect(previews[0].Status).To(Equal(span.PreviewFailed))
		Expect(previews[0].Error).To(Equal(`unwrap "process" as key_values: expected a list of {key, value} entries, got map[string]interface {}`))
	})

	It("answers an empty list for a draft with no rules", func() {
		code, previews := preview("")

		Expect(code).To(Equal(http.StatusOK))
		Expect(previews).To(BeEmpty())
	})

	It("refuses a draft whose unwrap option is not a list of rules", func() {
		handler := newProfileSampleHandler("/api/v1", dbcontext.New(), nil, http.NotFoundHandler(), NewSampleStore())
		response := post(handler, "/api/v1/profile/sample/unwrap", `{"profile":{"profile":"otel","query":"{}","provider":{"type":"opentelemetry","options":{"unwrap":"process.tags"}}}}`)

		Expect(response.Code).To(Equal(http.StatusBadRequest))
		Expect(response.Body.String()).To(ContainSubstring("unwrap"))
	})
})
