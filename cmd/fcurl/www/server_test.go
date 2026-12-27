package www

import (
	"context"
	"encoding/json"
	"github.com/flanksource/commons-db/curl"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServer(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Local workspace") }

var _ = Describe("workspace API", func() {
	var app http.Handler
	BeforeEach(func() {
		c, err := curl.NewClient(curl.Options{})
		Expect(err).NotTo(HaveOccurred())
		app, err = handler(context.Background(), c, Config{Dev: true}, "127.0.0.1:8080", "token")
		Expect(err).NotTo(HaveOccurred())
	})
	post := func(path, origin, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "http://127.0.0.1:8080/api/"+path, strings.NewReader(body))
		req.Header.Set("Origin", origin)
		req.Header.Set("X-Fcurl-Token", token)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		return w
	}
	It("requires the exact origin and token", func() {
		Expect(post("run", "http://elsewhere.test", "token", "").Code).To(Equal(403))
		Expect(post("run", "http://127.0.0.1:8080", "", "").Code).To(Equal(403))
	})
	It("limits protocol choices to enabled schemes", func() {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:8080/api/session", nil))
		var session struct{ Capabilities curl.Capabilities }
		Expect(json.Unmarshal(w.Body.Bytes(), &session)).To(Succeed())
		Expect(session.Capabilities.Protocols).To(ContainElement(curl.ProtocolHTTP))
		Expect(session.Capabilities.Protocols).NotTo(ContainElement(curl.ProtocolFILE))
	})
	It("serves an editor-compatible schema with conditional password validation", func() {
		req := httptest.NewRequest("GET", "http://127.0.0.1:8080/api/schema/http", nil)
		req.Header.Set("X-Fcurl-Token", "token")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		Expect(w.Code).To(Equal(200))
		Expect(strings.Contains(w.Body.String(), "dependentRequired")).To(BeFalse())
		Expect(w.Body.String()).To(ContainSubstring("\"allOf\""))
	})
	It("masks variables and inline passwords in previews", func() {
		w := post("preview", "http://127.0.0.1:8080", "token", `{"sources":[{"text":"url: https://example.test/{{key}}\nusername: test\npassword: sensitive"}],"variables":{"key":"private"}}`)
		Expect(w.Code).To(Equal(200), w.Body.String())
		Expect(w.Body.String()).NotTo(Or(ContainSubstring("sensitive"), ContainSubstring("private")))
	})
})
