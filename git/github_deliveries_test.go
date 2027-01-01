package git_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
)

var _ = Describe("GitHub App webhook deliveries", func() {
	It("lists the attempts since a time and asks for one again", func(ctx SpecContext) {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		Expect(err).NotTo(HaveOccurred())
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET /api/v3/app/hook/deliveries": func(r *http.Request) apiReply {
				if r.URL.Query().Get("cursor") == "" {
					return apiReply{Headers: map[string]string{"Link": `<{base}/api/v3/app/hook/deliveries?per_page=100&cursor=2>; rel="next"`},
						Body: `[{"id":3,"guid":"c","delivered_at":"2026-01-03T00:00:00Z","status_code":503,"event":"push"}]`}
				}
				return apiReply{Headers: map[string]string{"Link": `<{base}/api/v3/app/hook/deliveries?per_page=100&cursor=3>; rel="next"`},
					Body: `[{"id":2,"guid":"b","delivered_at":"2026-01-02T00:00:00Z","status_code":202},{"id":1,"guid":"a","delivered_at":"2025-12-01T00:00:00Z","status_code":202}]`}
			},
			"POST /api/v3/app/hook/deliveries/3/attempts": func(*http.Request) apiReply { return apiReply{Status: http.StatusAccepted, Body: "{}"} },
		})
		deliveries, err := git.NewGitHubDeliveries(models.Connection{Type: models.ConnectionTypeGithub, InsecureTLS: true, URL: api.Server.URL + "/api/v3",
			Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
			Properties:  map[string]string{"authType": "github-app", "appID": "123", "installationID": "42"}})
		Expect(err).NotTo(HaveOccurred())
		attempts, err := deliveries.List(ctx, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		Expect(err).NotTo(HaveOccurred())
		Expect(attempts).To(HaveExactElements(And(HaveField("GUID", "c"), HaveField("Succeeded()", false)), And(HaveField("GUID", "b"), HaveField("Succeeded()", true))))
		Expect(deliveries.Redeliver(ctx, 3)).To(Succeed())
		Expect(api.Calls()).To(HaveLen(3), "the attempts before since end the listing")
	})

	It("needs a GitHub App", func() {
		_, err := git.NewGitHubDeliveries(models.Connection{Name: "pat", Type: models.ConnectionTypeGithub, Password: "token"})
		Expect(err).To(MatchError(ContainSubstring(`"pat" is not a GitHub App`)))
	})
})
