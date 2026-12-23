package git_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("GitHub App installation authentication", func() {
	var key *rsa.PrivateKey
	var connection models.Connection
	BeforeEach(func() {
		var err error
		key, err = rsa.GenerateKey(rand.Reader, 2048)
		Expect(err).ToNot(HaveOccurred())
		connection = models.Connection{
			Type: models.ConnectionTypeGithub, InsecureTLS: true,
			Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
			Properties:  map[string]string{"authType": "github-app", "appID": "123", "installationID": "42"},
		}
	})

	It("mints a metadata token and separate tokens for each repository", func(ctx SpecContext) {
		const metadataToken, rulesToken, examplesToken = "metadata-token", "rules-token", "examples-token"
		var issued atomic.Int32
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"POST /api/v3/app/installations/42/access_tokens": func(*http.Request) apiReply {
				tokens := []string{metadataToken, rulesToken, examplesToken}
				return installationTokenReply(tokens[issued.Add(1)-1], time.Hour)
			},
			"GET /api/v3/installation/repositories":   reply(`{"repositories":[{"id":101,"name":"rules","full_name":"acme/rules","clone_url":"{base}/acme/rules.git"}]}`),
			"GET /api/v3/repos/acme/rules":            reply(`{"id":101,"full_name":"acme/rules"}`),
			"GET /api/v3/repos/acme/examples":         reply(`{"id":202,"full_name":"acme/examples"}`),
			"GET /api/v3/repos/acme/rules/pulls/1":    reply(`{"number":1}`),
			"GET /api/v3/repos/acme/examples/pulls/1": reply(`{"number":1}`),
		})
		connection.URL = api.Server.URL + "/api/v3"
		client, err := git.FromConnection(dbcontext.New(), connection)
		Expect(err).ToNot(HaveOccurred())
		Expect(client.Provider.Verify(ctx)).To(Succeed())
		list, err := client.Provider.ListRepositories(ctx, git.ListRepositoriesOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(list).To(HaveLen(1))
		Expect(list[0].FullName).To(Equal("acme/rules"))

		repo, err := client.Repository(list[0].CloneURL)
		Expect(err).ToNot(HaveOccurred())
		_, err = client.Provider.GetPullRequest(ctx, repo.URL, 1)
		Expect(err).ToNot(HaveOccurred())
		env, cleanup, err := repo.CommandEnv(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(cleanup)
		Expect(hasGitInstallationToken(env, rulesToken)).To(BeTrue())
		examples, err := client.Repository(api.Server.URL + "/acme/examples.git")
		Expect(err).ToNot(HaveOccurred())
		_, err = client.Provider.GetPullRequest(ctx, examples.URL, 1)
		Expect(err).ToNot(HaveOccurred())

		calls := api.Calls()
		Expect(calls).To(HaveLen(9))
		claims := &jwt.RegisteredClaims{}
		signed, err := jwt.ParseWithClaims(strings.TrimPrefix(calls[0].Authorization, "Bearer "), claims,
			func(*jwt.Token) (any, error) { return &key.PublicKey, nil }, jwt.WithValidMethods([]string{"RS256"}))
		Expect(err).ToNot(HaveOccurred())
		Expect(signed.Valid).To(BeTrue())
		Expect(claims.Issuer).To(Equal("123"))
		Expect(calls[0].Body).To(Equal(map[string]any{"permissions": map[string]any{"metadata": "read"}}))
		Expect(calls[1].Authorization).To(Equal("Bearer " + metadataToken))
		Expect(calls[2].Authorization).To(Equal("Bearer " + metadataToken))
		Expect(calls[3].Authorization).To(Equal("Bearer " + metadataToken))
		Expect(calls[4].Body).To(Equal(map[string]any{"repository_ids": []any{float64(101)}}))
		Expect(calls[5].Authorization).To(Equal("Bearer " + rulesToken))
		Expect(calls[7].Body).To(Equal(map[string]any{"repository_ids": []any{float64(202)}}))
		Expect(calls[8].Authorization).To(Equal("Bearer " + examplesToken))
	})

	It("refreshes a token approaching expiry with the same repository scope", func(ctx SpecContext) {
		var issued atomic.Int32
		const freshToken = "fresh-installation-token"
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"POST /app/installations/42/access_tokens": func(*http.Request) apiReply {
				switch issued.Add(1) {
				case 1:
					return installationTokenReply("metadata-token", time.Hour)
				case 2:
					return installationTokenReply("old-installation-token", time.Minute)
				default:
					return installationTokenReply(freshToken, time.Hour)
				}
			},
			"GET /repos/acme/rules": reply(`{"id":101,"full_name":"acme/rules"}`),
		})
		connection.URL = api.Server.URL
		client, err := git.FromConnection(dbcontext.New(), connection)
		Expect(err).ToNot(HaveOccurred())
		repo, err := client.Repository(api.Server.URL + "/acme/rules.git")
		Expect(err).ToNot(HaveOccurred())
		_, cleanup, err := repo.CommandEnv(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(cleanup)
		env, cleanup, err := repo.CommandEnv(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(cleanup)
		Expect(hasGitInstallationToken(env, freshToken)).To(BeTrue())
		calls := api.Calls()
		Expect(calls).To(HaveLen(4))
		Expect(calls[2].Body).To(Equal(map[string]any{"repository_ids": []any{float64(101)}}))
		Expect(calls[3].Body).To(Equal(calls[2].Body))
	})

	It("requests contents read permission for Git ref discovery", func(ctx SpecContext) {
		var issued atomic.Int32
		const readToken = "contents-read-token"
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"POST /app/installations/42/access_tokens": func(*http.Request) apiReply {
				if issued.Add(1) == 1 {
					return installationTokenReply("metadata-token", time.Hour)
				}
				return installationTokenReply(readToken, time.Hour)
			},
			"GET /repos/acme/rules": reply(`{"id":101,"full_name":"acme/rules"}`),
			"GET /acme/rules.git/info/refs": func(*http.Request) apiReply {
				return apiReply{Status: http.StatusForbidden}
			},
		})
		connection.URL = api.Server.URL
		client, err := git.FromConnection(dbcontext.New(), connection)
		Expect(err).ToNot(HaveOccurred())
		repo, err := client.Repository(api.Server.URL + "/acme/rules.git")
		Expect(err).ToNot(HaveOccurred())
		_, err = repo.LsRemote(ctx)
		Expect(err).To(HaveOccurred())
		calls := api.Calls()
		Expect(calls).To(HaveLen(4))
		Expect(calls[2].Body).To(Equal(map[string]any{
			"repository_ids": []any{float64(101)}, "permissions": map[string]any{"contents": "read"},
		}))
		Expect(calls[3].Path).To(Equal("/acme/rules.git/info/refs"))
		Expect(calls[3].Authorization).To(Equal(gitInstallationBasicAuth(readToken)))
	})

	It("keeps the repository token when pagination uses a numeric repository URL", func(ctx SpecContext) {
		var issued atomic.Int32
		const repositoryToken = "rules-token"
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"POST /app/installations/42/access_tokens": func(*http.Request) apiReply {
				if issued.Add(1) == 1 {
					return installationTokenReply("metadata-token", time.Hour)
				}
				return installationTokenReply(repositoryToken, time.Hour)
			},
			"GET /repos/acme/rules": reply(`{"id":101,"full_name":"acme/rules"}`),
			"GET /repos/acme/rules/issues/1/comments": func(*http.Request) apiReply {
				return apiReply{Body: `[]`, Headers: map[string]string{
					"Link": `<{base}/repositories/101/issues/1/comments?page=2>; rel="next"`,
				}}
			},
			"GET /repositories/101/issues/1/comments": reply(`[]`),
			"GET /repos/acme/rules/pulls/1/comments":  reply(`[]`),
			"GET /repos/acme/rules/issues/1/events":   reply(`[]`),
		})
		connection.URL = api.Server.URL
		client, err := git.FromConnection(dbcontext.New(), connection)
		Expect(err).ToNot(HaveOccurred())
		repo, err := client.Repository(api.Server.URL + "/acme/rules.git")
		Expect(err).ToNot(HaveOccurred())
		_, err = client.Provider.ListPullRequestActivity(ctx, repo.URL, 1)
		Expect(err).ToNot(HaveOccurred())
		calls := api.Calls()
		Expect(calls).To(HaveLen(7))
		Expect(calls[4].Path).To(Equal("/repositories/101/issues/1/comments"))
		Expect(calls[4].Authorization).To(Equal("Bearer " + repositoryToken))
	})

	It("fails a repository operation when the repository ID is unavailable", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"POST /app/installations/42/access_tokens": func(*http.Request) apiReply {
				return installationTokenReply("metadata-token", time.Hour)
			},
			"GET /repos/acme/rules": reply(`{"full_name":"acme/rules"}`),
		})
		connection.URL = api.Server.URL
		client, err := git.FromConnection(dbcontext.New(), connection)
		Expect(err).ToNot(HaveOccurred())
		repo, err := client.Repository(api.Server.URL + "/acme/rules.git")
		Expect(err).ToNot(HaveOccurred())
		_, _, err = repo.CommandEnv(ctx)
		Expect(err).To(MatchError(ContainSubstring("did not return a repository ID")))
		Expect(api.Calls()).To(HaveLen(2))
	})

	// Other modules call this function, and nothing in this one does.
	It("exports a token source limited to a scope, minting again only near expiry", func(ctx SpecContext) {
		lifetime := time.Hour
		var issued atomic.Int32
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"POST /api/v3/app/installations/42/access_tokens": func(*http.Request) apiReply {
				return installationTokenReply(fmt.Sprintf("token-%d", issued.Add(1)), lifetime)
			},
		})
		connection.URL = api.Server.URL + "/api/v3"
		source, err := git.GitHubAppTokenSource(connection, git.GitHubAppTokenScope{
			Repositories: []string{"rules", "examples"}, Permissions: map[string]string{"contents": "write"},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(api.Calls()).To(BeEmpty(), "building a source makes no request")
		Expect(source(ctx)).To(Equal("token-1"))
		Expect(source(ctx)).To(Equal("token-1"))
		Expect(api.Calls()).To(HaveLen(1))
		Expect(api.Calls()[0].Body).To(Equal(map[string]any{
			"repositories": []any{"examples", "rules"}, "permissions": map[string]any{"contents": "write"},
		}))

		lifetime = time.Minute
		whole, err := git.GitHubAppTokenSource(connection, git.GitHubAppTokenScope{})
		Expect(err).ToNot(HaveOccurred())
		Expect(whole(ctx)).To(Equal("token-2"))
		Expect(whole(ctx)).To(Equal("token-3"))
		Expect(api.Calls()[1].Body).To(BeEmpty())
	})

	DescribeTable("refuses a token scope it cannot limit to", func(scope git.GitHubAppTokenScope, message string) {
		_, err := git.GitHubAppTokenSource(connection, scope)
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("a repository with its owner", git.GitHubAppTokenScope{Repositories: []string{"acme/rules"}}, "without its owner"),
		Entry("a repository without a name", git.GitHubAppTokenScope{Repositories: []string{""}}, "without its owner"),
		Entry("a repository ID of 0", git.GitHubAppTokenScope{RepositoryIDs: []int64{0}}, "must be positive"),
		Entry("a permission without an access level", git.GitHubAppTokenScope{Permissions: map[string]string{"contents": ""}}, "needs a name and an access level"),
	)

	It("refuses a connection that is not a GitHub App's", func() {
		connection.Properties["authType"] = "token"
		_, err := git.GitHubAppTokenSource(connection, git.GitHubAppTokenScope{})
		Expect(err).To(MatchError(ContainSubstring("is not a GitHub App connection")))
	})
})

func installationTokenReply(token string, lifetime time.Duration) apiReply {
	expires := time.Now().Add(lifetime).UTC().Format(time.RFC3339)
	return apiReply{Body: fmt.Sprintf(`{"token":%q,"expires_at":%q}`, token, expires)}
}

func gitInstallationBasicAuth(token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
}

func hasGitInstallationToken(env []string, token string) bool {
	want := "=Authorization: " + gitInstallationBasicAuth(token)
	return slices.ContainsFunc(env, func(value string) bool { return strings.HasSuffix(value, want) })
}
