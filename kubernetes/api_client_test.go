package kubernetes

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

var _ = Describe("APIClient", func() {
	var handler http.HandlerFunc
	var server *httptest.Server
	var client *APIClient

	BeforeEach(func() {
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler(w, r) }))
		DeferCleanup(server.Close)
		var err error
		client, err = NewAPIClient(&rest.Config{Host: server.URL + "/clusters/one"}, http.DefaultTransport)
		Expect(err).NotTo(HaveOccurred())
	})

	It("reads below the path that the server's address has", func(ctx SpecContext) {
		handler = func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"path":"`+r.Method+" "+r.URL.Path+`"}`)
		}
		var out map[string]string
		Expect(client.Get(ctx, &out, "api", "v1", "namespaces", "uat")).To(Succeed())
		Expect(out).To(Equal(map[string]string{"path": "GET /clusters/one/api/v1/namespaces/uat"}))
	})

	It("lists Helm secrets with selectors under the cluster prefix", func(ctx SpecContext) {
		handler = func(w http.ResponseWriter, r *http.Request) {
			Expect(r.URL.Path).To(Equal("/clusters/one/api/v1/namespaces/team/secrets"))
			Expect(r.URL.RawQuery).To(Equal("fieldSelector=type%3Dhelm.sh%2Frelease.v1&labelSelector=status%3Ddeployed%2Cname%3Dapp&limit=1"))
			_, _ = io.WriteString(w, `{"items":[{"data":{"release":"YQ=="}}]}`)
		}
		list, err := client.CoreV1().Secrets("team").List(ctx, metav1.ListOptions{FieldSelector: "type=helm.sh/release.v1", LabelSelector: "status=deployed,name=app", Limit: 1})
		Expect(err).NotTo(HaveOccurred())
		Expect(list.Items[0].Data["release"]).To(Equal([]byte("a")))
	})

	DescribeTable("decodes responses larger than 8 MiB without Content-Length", func(ctx SpecContext, code int) {
		handler = func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			w.(http.Flusher).Flush()
			_, _ = io.WriteString(w, strings.Repeat(" ", 8<<20)+`{"kind":"Status","message":"complete","reason":"NotFound","code":404}`)
		}
		var status metav1.Status
		err := client.Get(ctx, &status, "api")
		if code == http.StatusOK {
			Expect(err).NotTo(HaveOccurred())
			Expect(status.Message).To(Equal("complete"))
		} else {
			Expect(apierrors.IsNotFound(err)).To(BeTrue(), "%v", err)
			Expect(err).To(MatchError(ContainSubstring("complete")))
		}
	}, Entry("success", http.StatusOK), Entry("error", http.StatusNotFound))

	It("does not retry generic creates", func(ctx SpecContext) {
		calls := 0
		handler = func(w http.ResponseWriter, _ *http.Request) {
			calls++
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		}
		Expect(client.Create(ctx, struct{}{}, &struct{}{}, "api")).To(MatchError(ContainSubstring("429")))
		Expect(calls).To(Equal(1))
	})

	It("posts json", func(ctx SpecContext) {
		handler = func(w http.ResponseWriter, r *http.Request) {
			Expect(r.Header.Get("Content-Type")).To(Equal("application/json"))
			w.WriteHeader(http.StatusCreated)
			_, _ = io.Copy(w, r.Body)
		}
		var out map[string]string
		Expect(client.Create(ctx, map[string]string{"kind": "Echo"}, &out, "api")).To(Succeed())
		Expect(out).To(Equal(map[string]string{"kind": "Echo"}))
	})

	It("returns the api server's status as client-go does", func(ctx SpecContext) {
		handler = func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"namespaces \"uat\" not found","reason":"NotFound","code":404}`)
		}
		err := client.Get(ctx, &struct{}{}, "api")
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		Expect(err).To(MatchError(ContainSubstring(`namespaces "uat" not found`)))
	})

	It("reports an answer that is not from an api server", func(ctx SpecContext) {
		handler = func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "upstream", http.StatusBadGateway) }
		Expect(client.Get(ctx, &struct{}{}, "api")).To(MatchError("GET /clusters/one/api: 502 Bad Gateway"))
	})

	It("does not follow a redirect with the credentials", func(ctx SpecContext) {
		asked := 0
		handler = func(w http.ResponseWriter, r *http.Request) {
			asked++
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}
		Expect(client.Get(ctx, &struct{}{}, "api")).To(MatchError(ContainSubstring("302 Found")))
		Expect(asked).To(Equal(1))
	})

	DescribeTable("refuses a segment that would change the path", func(ctx SpecContext, segment string) {
		handler = func(http.ResponseWriter, *http.Request) { Fail("a request was sent") }
		Expect(client.Get(ctx, &struct{}{}, "api", segment)).To(MatchError(ContainSubstring("invalid kubernetes api path segment")))
	}, Entry("empty", ""), Entry("parent", ".."), Entry("two", "a/b"), Entry("escaped", "a%2fb"))
})
