package profiles

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Mapping sample endpoint", func() {
	const mappingPath = "/api/v1/profile/sample/mapping"
	var handler *profileSampleHandler
	BeforeEach(func() {
		handler = newProfileSampleHandler("/api/v1", dbcontext.New(), nil, &recordingHandler{}, NewSampleStore())
	})
	// mapRetained previews profile over rows retained the way /profile/sample
	// retains them, naming the sample by its id.
	mapRetained := func(profile, rows string) *httptest.ResponseRecorder {
		var retained []query.Row
		Expect(json.Unmarshal([]byte(rows), &retained)).To(Succeed())
		id, err := handler.samples.retain(retained)
		Expect(err).NotTo(HaveOccurred())
		return post(handler, mappingPath, fmt.Sprintf(`{"profile":%s,"sampleId":%q}`, profile, id))
	}
	decode := func(response *httptest.ResponseRecorder) query.MappingPreview {
		var result query.MappingPreview
		Expect(json.Unmarshal(response.Body.Bytes(), &result)).To(Succeed())
		return result
	}
	errorPayload := func(response *httptest.ResponseRecorder) map[string]any {
		Expect(response.Header().Get("Content-Type")).To(Equal("application/json"))
		var payload map[string]any
		Expect(json.Unmarshal(response.Body.Bytes(), &payload)).To(Succeed())
		return payload
	}

	It("returns normalized values and available columns from canonical mappings", func() {
		response := mapRetained(`{"render":"traces","spans":{"service":{"source":"component"}}}`, `[{"traceID":"t","spanID":"s","startTime":1793613600000100,"duration":250,"component":"checkout"}]`)
		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		result := decode(response)
		Expect(result.NormalizedRows[0]["service"]).To(Equal("checkout"))
		Expect(result.AvailableColumns).NotTo(ContainElement(HaveField("Name", "component")))
	})
	It("keeps numeric sample fields numeric for CEL mappings", func() {
		response := mapRetained(`{"columns":[{"name":"doubled","cel":"row.value * 2.0"}]}`, `[{"value":3}]`)
		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		Expect(decode(response).Rows[0]["doubled"]).To(Equal(float64(6)))
	})
	It("maps retained Jaeger rows without resolving a provider", func() {
		response := mapRetained(`{"profile":"draft","render":"traces","columns":[{"name":"title","cel":"row.span_id + ' mapped'"}]}`, `[{"traceID":"trace","spanID":"span","startTime":1793613600000100,"duration":250}]`)
		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		result := decode(response)
		Expect(result.Rows[0]["title"]).To(Equal("span mapped"))
		Expect(result.Rows[0]).To(HaveKey("_trace"))
	})
	It("reports invalid spans", func() {
		response := mapRetained(`{"render":"traces"}`, `[{}]`)
		Expect(response.Code).To(Equal(http.StatusUnprocessableEntity))
	})

	It("previews the rows a /profile/sample call retained, by the sampleId it returned", func() {
		original, err := query.GetProvider("opensearch")
		Expect(err).ToNot(HaveOccurred())
		query.RegisterProvider(sampleInspectionProvider{})
		DeferCleanup(func() { query.RegisterProvider(original) })

		sampled := post(handler, "/api/v1/profile/sample", `{"profile":{"profile":"sample","query":"{}","provider":{"type":"opensearch"}}}`)
		Expect(sampled.Code).To(Equal(http.StatusOK), sampled.Body.String())
		var sample struct {
			SampleID         string      `json:"sampleId"`
			MappingInputRows []query.Row `json:"mappingInputRows"`
		}
		Expect(json.Unmarshal(sampled.Body.Bytes(), &sample)).To(Succeed())
		Expect(sample.SampleID).NotTo(BeEmpty())
		Expect(sample.MappingInputRows).To(Equal([]query.Row{{"service": "api"}}))

		response := post(handler, mappingPath, fmt.Sprintf(`{"profile":{"columns":[{"name":"svc","source":"service"}]},"sampleId":%q}`, sample.SampleID))
		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		Expect(decode(response).Rows).To(Equal([]query.Row{{"svc": "api"}}))
	})

	// A server that builds a Service per request, to run each under that
	// request's context, still maps the sample an earlier request took.
	It("maps a sample one Service retained through another sharing its Samples", func() {
		original, err := query.GetProvider("opensearch")
		Expect(err).ToNot(HaveOccurred())
		query.RegisterProvider(sampleInspectionProvider{})
		DeferCleanup(func() { query.RegisterProvider(original) })
		samples := NewSampleStore()
		perRequest := func() http.Handler {
			service, err := New(Options{
				Store:      func() (profilestore.Store, error) { return nil, nil },
				Context:    func() dbcontext.Context { return dbcontext.New() },
				DecodeBody: func(_ context.Context, body map[string]any) (map[string]any, error) { return body, nil },
				Samples:    samples,
			})
			Expect(err).ToNot(HaveOccurred())
			handler, err := service.Handler("/api/v1", http.NotFoundHandler())
			Expect(err).ToNot(HaveOccurred())
			return handler
		}

		sampled := post(perRequest(), "/api/v1/profile/sample", `{"profile":{"profile":"sample","query":"{}","provider":{"type":"opensearch"}}}`)
		Expect(sampled.Code).To(Equal(http.StatusOK), sampled.Body.String())
		var sample struct {
			SampleID string `json:"sampleId"`
		}
		Expect(json.Unmarshal(sampled.Body.Bytes(), &sample)).To(Succeed())

		response := post(perRequest(), mappingPath, fmt.Sprintf(`{"profile":{"columns":[{"name":"svc","source":"service"}]},"sampleId":%q}`, sample.SampleID))
		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		Expect(decode(response).Rows).To(Equal([]query.Row{{"svc": "api"}}))
	})

	It("answers a sample id the server no longer holds with 410 sample_expired", func() {
		response := post(handler, mappingPath, `{"profile":{},"sampleId":"evicted"}`)
		Expect(response.Code).To(Equal(http.StatusGone))
		Expect(errorPayload(response)).To(And(
			HaveKeyWithValue("code", sampleCodeSampleExpired),
			HaveKeyWithValue("error", ContainSubstring("run the sample again")),
		))
	})

	It("maps rows the caller made itself, such as one value previewed as a data type", func() {
		response := post(handler, mappingPath, `{"profile":{"columns":[{"name":"duration","source":"value","type":"duration"}]},"rows":[{"value":1500}]}`)
		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		Expect(decode(response).Rows).To(HaveLen(1))
	})

	DescribeTable("refuses a request that does not name exactly one input",
		func(body string) {
			response := post(handler, mappingPath, body)
			Expect(response.Code).To(Equal(http.StatusBadRequest))
			Expect(errorPayload(response)).To(HaveKeyWithValue("code", sampleCodeInvalidRequest))
		},
		Entry("neither a sample id nor rows", `{"profile":{}}`),
		Entry("both a sample id and rows", `{"profile":{},"sampleId":"s","rows":[]}`),
	)

	It("answers a draft over the request limit with 413, naming the limit", func() {
		oversized := fmt.Sprintf(`{"profile":{"profile":%q},"sampleId":"s"}`, strings.Repeat("x", sampleRequestLimit))
		response := post(handler, mappingPath, oversized)
		Expect(response.Code).To(Equal(http.StatusRequestEntityTooLarge))
		Expect(errorPayload(response)).To(And(
			HaveKeyWithValue("code", sampleCodePayloadTooLarge),
			HaveKeyWithValue("context", HaveKeyWithValue("limitBytes", float64(sampleRequestLimit))),
			HaveKeyWithValue("hint", Not(BeEmpty())),
		))
	})
})
