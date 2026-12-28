package connections

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
)

var _ = Describe("a credential of another connection", func() {
	const vault = "connection://telltale-vault/billing"

	DescribeTable("is accepted in a saved connection only where it is a source", func(field, expected string) {
		layers, policy := newLayeredStore(), Policy{SecretSources: []string{SourceSecret}, URLSources: []string{SourceValue}}
		body := func() map[string]any {
			body := map[string]any{"name": "billing", "type": models.ConnectionTypeHTTP, "url": "https://billing.example.com"}
			switch field {
			case "password":
				body[field] = vault
			case "headers":
				body["properties"] = map[string]any{field: `[{"name":"X-Billing-Key","valueFrom":{"connection":"` + vault + `"}}]`}
			default:
				body["properties"] = map[string]any{field: vault}
			}
			return body
		}
		_, err := newStoreService(newAppStoreProvider(layers, nil), policy).Create(context.Background(), body())
		expectStatus(err, http.StatusBadRequest, "literal_secret")
		Expect(err).To(MatchError(ContainSubstring(expected)))

		policy.SecretSources = append(policy.SecretSources, SourceConnection)
		_, err = newStoreService(newAppStoreProvider(layers, nil), policy).Create(context.Background(), body())
		Expect(err).NotTo(HaveOccurred())
		Expect(layers.find("billing")).NotTo(BeNil())
	},
		Entry("the password", "password", "password is a connection reference; it must come from secret"),
		Entry("a property", "bearer", "properties.bearer is a connection reference"),
		Entry("a header", "headers", "header X-Billing-Key is a connection reference"),
	)

	Describe("in a draft", func() {
		post := func(action, body string) string {
			GinkgoHelper()
			ctx := dbcontext.New().WithConnectionResolver(func(dbcontext.Context, string) (*models.Connection, error) {
				return &models.Connection{Type: "telltale-vault", Password: "hunter2-hunter2"}, nil
			})
			recorder := httptest.NewRecorder()
			newConnectionActionsHandler("/api", ctx, http.NotFoundHandler()).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/connection/"+action, strings.NewReader(body)))
			Expect(recorder.Code).To(Equal(http.StatusOK), recorder.Body.String())
			return recorder.Body.String()
		}

		It("is not shown, whatever the field", func() {
			shown := post("resolve", `{"type":"http","url":"`+vault+`","username":"`+vault+`","properties":{"region":"`+vault+`","headers":"[{\"name\":\"X-Key\",\"valueFrom\":{\"connection\":\"`+vault+`\"}}]"}}`)
			Expect(shown).To(And(ContainSubstring("X-Key"), Not(ContainSubstring("hunter2-hunter2"))))
			Expect(post("test", `{"type":"http","url":"`+vault+`"}`)).To(And(ContainSubstring("a test would show"), Not(ContainSubstring("hunter2"))))
		})

		It("is sent as a header by a test", func() {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Key") != "hunter2-hunter2" {
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			DeferCleanup(server.Close)
			Expect(post("test", `{"type":"http","url":"`+server.URL+`","properties":{"headers":"[{\"name\":\"X-Key\",\"valueFrom\":{\"connection\":\"`+vault+`\"}}]"}}`)).To(ContainSubstring(`"ok":true`))
		})
	})
})
