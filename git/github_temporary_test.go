package git_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"time"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a GitHub App installation token of its own", func() {
	It("is scoped as asked, and revoked with itself", func(ctx SpecContext) {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		Expect(err).NotTo(HaveOccurred())
		var revokedWith string
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"POST /api/v3/app/installations/42/access_tokens": func(*http.Request) apiReply { return installationTokenReply("minted", time.Hour) },
			"DELETE /api/v3/installation/token": func(r *http.Request) apiReply {
				revokedWith = r.Header.Get("Authorization")
				return reply(``)(r)
			},
		})
		connection := models.Connection{Type: models.ConnectionTypeGithub, InsecureTLS: true, URL: api.Server.URL + "/api/v3",
			Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
			Properties:  map[string]string{"authType": "github-app", "appID": "123", "installationID": "42"}}
		token, err := git.NewInstallationToken(ctx, connection, git.InstallationTokenOptions{Repositories: []string{"rules"}, Permissions: map[string]string{"contents": "read"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(token.Token).To(Equal("minted"))
		Expect(token.ExpiresAt).To(BeTemporally("~", time.Now().Add(time.Hour), time.Minute))
		Expect(api.Calls()[0].Body).To(BeEquivalentTo(map[string]any{"repositories": []any{"rules"}, "permissions": map[string]any{"contents": "read"}}))
		Expect(token.Revoke(ctx)).To(Succeed())
		Expect(revokedWith).To(Equal("Bearer minted"))
	})

	It("needs a GitHub App", func(ctx SpecContext) {
		_, err := git.NewInstallationToken(ctx, models.Connection{Name: "pat", Type: models.ConnectionTypeGithub, Password: "token"}, git.InstallationTokenOptions{})
		Expect(err).To(MatchError(ContainSubstring(`"pat" is not a GitHub App`)))
	})
})
