package observability

import (
	"encoding/json"
	netHTTP "net/http"
	"net/http/httptest"

	"github.com/flanksource/commons/har"
	"github.com/flanksource/commons/logger"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// metadataContext captures HAR without bodies, as log.level.<feature>.har=debug does.
type metadataContext struct{ collector *har.Collector }

func (c metadataContext) HARCollector() *har.Collector { return c.collector }
func (c metadataContext) EffectiveHARCollector(string, *har.Collector) *har.Collector {
	return c.collector
}
func (c metadataContext) EffectiveHARLevel(string) (logger.LogLevel, string) {
	return logger.Debug, "test"
}
func (c metadataContext) HTTPLoggingContent(string) (bool, bool) { return false, false }

var _ = Describe("metadata HAR capture", func() {
	It("records presigned URLs without their credentials", func() {
		const fakeSecret = "FAKE-SECRET-0123456789-NOT-A-REAL-CREDENTIAL"
		server := httptest.NewServer(netHTTP.HandlerFunc(func(netHTTP.ResponseWriter, *netHTTP.Request) {}))
		DeferCleanup(server.Close)
		collector := har.NewCollector(har.DefaultConfig())

		client := &netHTTP.Client{Transport: ApplyHTTPObservability(metadataContext{collector}, "s3", nil, nil)}
		resp, err := client.Get(server.URL + "/object?part=2&X-Amz-Security-Token=" + fakeSecret + "&X-Amz-Signature=" + fakeSecret + "&X-Amz-Credential=" + fakeSecret)
		Expect(err).ToNot(HaveOccurred())
		Expect(resp.Body.Close()).To(Succeed())

		Expect(collector.Entries()).To(HaveLen(1))
		recorded, err := json.Marshal(collector.Entries())
		Expect(err).ToNot(HaveOccurred())
		Expect(string(recorded)).To(And(ContainSubstring("/object"), ContainSubstring("part")))
		Expect(string(recorded)).ToNot(ContainSubstring(fakeSecret))
	})
})
