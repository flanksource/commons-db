// Specs for the query app mounted under a host's prefix, as a host that
// composes it over a trace store's API (traceserve.Handler) serves it.
package www_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/cmd/query/www"
)

const mount = "/query/run-1"

func get(server *httptest.Server, path string) *http.Response {
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Get(server.URL + mount + path)
	Expect(err).ToNot(HaveOccurred())
	DeferCleanup(response.Body.Close)
	return response
}

var _ = Describe("the query app under a mount", func() {
	var server *httptest.Server

	BeforeEach(func() {
		assets := GinkgoT().TempDir()
		GinkgoT().Setenv("QUERY_ASSETS_DIR", assets)
		Expect(os.Mkdir(filepath.Join(assets, "assets"), 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(assets, "index.html"), []byte(`<base href="/" /><title>Disk bundle</title>`), 0o644)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(assets, "assets", "app.js.map"), []byte(`{"version":3}`), 0o644)).To(Succeed())
		app, err := www.Handler()
		Expect(err).ToNot(HaveOccurred())
		server = httptest.NewServer(http.StripPrefix(mount, app))
		DeferCleanup(server.Close)
	})

	It("serves the configured disk bundle and its source map under the mount", func() {
		page := get(server, "/")
		Expect(page.StatusCode).To(Equal(http.StatusOK))
		Expect(io.ReadAll(page.Body)).To(Equal([]byte(`<base href="/query/run-1/" /><title>Disk bundle</title>`)))

		sourceMap := get(server, "/assets/app.js.map")
		Expect(sourceMap.StatusCode).To(Equal(http.StatusOK))
		Expect(io.ReadAll(sourceMap.Body)).To(Equal([]byte(`{"version":3}`)))
		Expect(get(server, "/assets/missing.js").StatusCode).To(Equal(http.StatusNotFound))
	})

	It("links a kind's window to the app's page for its result profile, under the mount", func() {
		window := "stream=s1&afterSeq=1&toSeq=3"
		response := get(server, "/traces/http_proxy?"+window)
		Expect(response.StatusCode).To(Equal(http.StatusFound))
		location := response.Header.Get("Location")
		base, err := url.Parse(server.URL + mount + "/traces/http_proxy")
		Expect(err).ToNot(HaveOccurred())
		Expect(base.ResolveReference(&url.URL{Path: strings.SplitN(location, "?", 2)[0]}).Path).To(Equal(mount + "/profile-traces-http-proxy"))
		Expect(location).To(HaveSuffix("?" + window))
	})
})
