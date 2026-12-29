package projections

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/types"
	ginkgo "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = ginkgo.Describe("HTTP projection credentials", func() {
	var sent []http.Header
	var projection Projection

	ginkgo.BeforeEach(func() {
		sent = nil
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sent = append(sent, r.Header.Clone())
			_, _ = w.Write([]byte(`{}`))
		}))
		ginkgo.DeferCleanup(server.Close)
		dir := ginkgo.GinkgoT().TempDir()
		connectionDir(dir)
		writeProjectionTestFile(dir, "target.yaml", "entries: [{id: api}]\n")
		projection = mappedProjection(dir, "")
		projection.manifest = filepath.Join(dir, "projection.yaml")
		projection.Spec.Source.Query = ProjectionQuery{HTTP: &ProjectionHTTPQuery{HTTPConnection: connection.HTTPConnection{
			URL:     server.URL,
			Bearer:  types.EnvVar{ValueStatic: "$(ACME_TOKEN)"},
			Headers: []types.EnvVar{{Name: "X-Acme", ValueStatic: "key-$(ACME_KEY)"}},
		}}}
	})

	ginkgo.It("are read from the environment", func() {
		ginkgo.GinkgoT().Setenv("ACME_TOKEN", "abc")
		ginkgo.GinkgoT().Setenv("ACME_KEY", "1")
		_, err := Run(context.New(), []Projection{projection}, Options{})
		Expect(err).ToNot(HaveOccurred())
		Expect(sent).To(HaveLen(1))
		Expect(sent[0]).To(And(HaveKeyWithValue("Authorization", []string{"Bearer abc"}), HaveKeyWithValue("X-Acme", []string{"key-1"})))
		Expect(projection.Spec.Source.Query.HTTP.Headers[0].ValueStatic).To(Equal("key-$(ACME_KEY)"))
	})

	ginkgo.It("name a variable that is not set, and send nothing", func() {
		ginkgo.GinkgoT().Setenv("ACME_TOKEN", "")
		ginkgo.GinkgoT().Setenv("ACME_KEY", "1")
		_, err := Run(context.New(), []Projection{projection}, Options{})
		Expect(err).To(MatchError(ContainSubstring("spec.source.query.http.bearer: ACME_TOKEN is not set")))
		Expect(sent).To(BeEmpty())
	})
})
