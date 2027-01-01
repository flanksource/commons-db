package pricing_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/cloud/pricing"
)

func TestPricing(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "cloud/pricing")
}

func must[T any](value T, err error) T {
	GinkgoHelper()
	Expect(err).NotTo(HaveOccurred())
	return value
}

// The lists in testdata are the real ones of December 2026, cut down to a few products.
var _ = Describe("the price lists of AWS", func() {
	var (
		asked  []string
		answer func(w http.ResponseWriter, r *http.Request)
		prices *pricing.AWS
	)
	BeforeEach(func() {
		asked = nil
		answer = func(w http.ResponseWriter, r *http.Request) {
			parts := strings.Split(r.URL.Path, "/")
			http.ServeFile(w, r, filepath.Join("testdata", parts[4]+"-"+parts[6]+".json"))
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked = append(asked, r.URL.Path)
			// The name index.json would redirect.
			r.URL.Path = strings.TrimSuffix(r.URL.Path, "/index.json")
			answer(w, r)
		}))
		DeferCleanup(server.Close)
		prices = must(pricing.NewAWS(pricing.Options{Endpoint: server.URL}))
	})

	DescribeTable("have a price for", func(ctx SpecContext, service, region, usage, unit string, quantity, cost float64) {
		price := must(prices.Price(ctx, pricing.AWSItem{Service: service, Region: region, Usage: usage}))
		Expect(price.Unit).To(Equal(unit))
		Expect(price.Cost(quantity)).To(BeNumerically("~", cost, 1e-9))
		Expect(price.Of.Year()).To(Equal(2026))
	},
		Entry("a key, after the region's name", "awskms", "eu-west-1", "KMS-Keys", "Keys", 2.0, 2.0),
		Entry("signatures, and not those of RSA", "awskms", "eu-west-1", "KMS-Requests-Asymmetric", "Requests", 10_000.0, 0.15),
		Entry("storage, after the region's short name", "AmazonS3", "eu-west-1", "TimedStorage-ByteHrs", "GB-Mo", 10.0, 0.23),
		Entry("storage over several tiers", "AmazonS3", "eu-west-1", "TimedStorage-ByteHrs", "GB-Mo", 51_300.0, 51_200*0.023+100*0.022),
		Entry("storage where nothing is in front of it, and not that of tables", "AmazonS3", "us-east-1", "TimedStorage-ByteHrs", "GB-Mo", 10.0, 0.23),
		Entry("nothing used", "awskms", "eu-west-1", "KMS-Keys", "Keys", 0.0, 0.0),
	)

	It("are read once", func(ctx SpecContext) {
		for range 2 {
			must(prices.Price(ctx, pricing.AWSItem{Service: "awskms", Region: "eu-west-1", Usage: "KMS-Keys"}))
		}
		Expect(asked).To(Equal([]string{"/offers/v1.0/aws/awskms/current/eu-west-1/index.json"}))
	})

	It("never give a price that they do not have", func(ctx SpecContext) {
		_, err := prices.Price(ctx, pricing.AWSItem{Service: "awskms", Region: "eu-west-1", Usage: "Keys"})
		Expect(err).To(MatchError(pricing.ErrNoPrice), "a part of a name is not one")
		_, err = prices.Price(ctx, pricing.AWSItem{Service: "awskms", Region: "xx-nowhere-1", Usage: "KMS-Keys"})
		Expect(err).To(MatchError(pricing.ErrNoPrice))
		Expect(err).To(MatchError(ContainSubstring("xx-nowhere-1")))
		_, err = prices.Price(ctx, pricing.AWSItem{Service: "awskms", Region: "../../x", Usage: "KMS-Keys"})
		Expect(err).To(MatchError(ContainSubstring("a region")))
	})

	DescribeTable("say what is wrong with them", func(ctx SpecContext, body, why string) {
		answer = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }
		_, err := prices.Price(ctx, pricing.AWSItem{Service: "awskms", Region: "eu-west-1", Usage: "KMS-Keys"})
		Expect(err).To(MatchError(ContainSubstring(why)))
	},
		Entry("a page that is no list", "<html>", "invalid character"),
		Entry("another currency", awsOne(`{"d":{"beginRange":"0","pricePerUnit":{"CNY":"1"}}}`), "not in US dollars"),
		Entry("a gap at the start", awsOne(`{"d":{"beginRange":"5","pricePerUnit":{"USD":"1"}}}`), "not at 0"),
		Entry("two prices for the same", awsOne(`{"a":{"beginRange":"0","pricePerUnit":{"USD":"1"}},"b":{"beginRange":"0","pricePerUnit":{"USD":"2"}}}`), "two prices"),
		Entry("no price at all", awsOne(`{}`), "does not have it"),
	)

	It("say so if they cannot be reached", func() {
		server := httptest.NewServer(http.NotFoundHandler())
		server.Close()
		away := must(pricing.NewAWS(pricing.Options{Endpoint: server.URL}))
		_, err := away.Price(context.Background(), pricing.AWSItem{Service: "awskms", Region: "eu-west-1", Usage: "KMS-Keys"})
		Expect(err).To(MatchError(ContainSubstring("connection refused")))
	})
})

func awsOne(dimensions string) string {
	return `{"products":{"A":{"attributes":{"usagetype":"eu-west-1-KMS-Keys"}}},"terms":{"OnDemand":{"A":{"A.B":{"priceDimensions":` + dimensions + `}}}}}`
}

var _ = Describe("the retail prices of Azure", func() {
	var filter string
	reader := func(answer []byte) *pricing.Azure {
		GinkgoHelper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			filter = must(url.ParseQuery(r.URL.RawQuery)).Get("$filter")
			_, _ = w.Write(answer)
		}))
		DeferCleanup(server.Close)
		return must(pricing.NewAzure(pricing.Options{Endpoint: server.URL}))
	}
	item := pricing.AzureItem{Region: "westeurope", Service: "Key Vault", Product: "Key Vault", SKU: "Premium", Meter: "Operations"}

	It("are for one of each, whatever the list counts in", func(ctx SpecContext) {
		price := must(reader(must(os.ReadFile("testdata/azure-operations.json"))).Price(ctx, item))
		Expect(price.Cost(20_000)).To(BeNumerically("~", 0.06, 1e-9))
		Expect(price.Of).To(BeTemporally("~", time.Now(), time.Minute))
		Expect(filter).To(Equal("priceType eq 'Consumption' and armRegionName eq 'westeurope' and serviceName eq 'Key Vault' and productName eq 'Key Vault' and skuName eq 'Premium' and meterName eq 'Operations'"))
	})

	It("have tiers in any order", func(ctx SpecContext) {
		price := must(reader(must(os.ReadFile("testdata/azure-hsm-key.json"))).Price(ctx, item))
		Expect(price.Cost(251)).To(BeNumerically("~", 250*5+2.5, 1e-9))
	})

	It("take a name as it is", func(ctx SpecContext) {
		quoted := item
		quoted.Meter = "x' or meterName ne 'y"
		_, err := reader([]byte(`{"Items":[]}`)).Price(ctx, quoted)
		Expect(err).To(MatchError(pricing.ErrNoPrice))
		Expect(filter).To(HaveSuffix("meterName eq 'x'' or meterName ne ''y'"))
	})

	DescribeTable("are refused with", func(ctx SpecContext, body, why string) {
		_, err := reader([]byte(body)).Price(ctx, item)
		Expect(err).To(MatchError(ContainSubstring(why)))
	},
		Entry("another currency", `{"Items":[{"currencyCode":"EUR","unitOfMeasure":"1","retailPrice":1}]}`, `in "EUR"`),
		Entry("a unit that nobody knows", `{"Items":[{"currencyCode":"USD","unitOfMeasure":"some","retailPrice":1}]}`, `for "some"`),
		Entry("two units", `{"Items":[{"currencyCode":"USD","unitOfMeasure":"1 GB","retailPrice":1},{"currencyCode":"USD","unitOfMeasure":"1 Hour","retailPrice":1}]}`, "as GB and as Hour"),
		Entry("more of them on another page", `{"Items":[],"NextPageLink":"https://prices.azure.com/next"}`, "more than one page"),
	)
})

var _ = Describe("the prices of Google Cloud KMS", func() {
	DescribeTable("are those of its page", func(item pricing.GCPKMS, quantity, cost float64) {
		price := must(pricing.GCPKMSPrice(item))
		Expect(price.Cost(quantity)).To(BeNumerically("~", cost, 0.001))
		Expect(price.Source).To(Equal("https://cloud.google.com/kms/pricing"))
		Expect(price.Of).NotTo(BeZero())
	},
		Entry(nil, pricing.GCPSoftwareKey, 1.0, 0.06),
		Entry(nil, pricing.GCPHSMKey, 1.0, 1.0),
		Entry(nil, pricing.GCPHSMCurveKey, 1.0, 2.5),
		Entry(nil, pricing.GCPHSMCurveKey, 2001.0, 5001.0),
		Entry(nil, pricing.GCPOperation, 10_000.0, 0.03),
		Entry(nil, pricing.GCPHSMCurveOperation, 10_000.0, 0.15),
	)

	It("are not made up", func() {
		_, err := pricing.GCPKMSPrice("a satellite")
		Expect(err).To(MatchError(pricing.ErrNoPrice))
	})
})
