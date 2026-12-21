package jira_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"

	httpclient "github.com/flanksource/commons/http"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/jira"
	"github.com/flanksource/commons-db/types"
)

const (
	email     = "dev@example.com"
	apiToken  = "api-token-value"
	oauthTok  = "oauth-token-value"
	accountID = "acct-1"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// sendTo is an HTTP client that delivers every request, whatever its host, to
// server, so api.atlassian.com URLs are served by the test.
func sendTo(server *httptest.Server) *httpclient.Client {
	target, err := url.Parse(server.URL)
	Expect(err).ToNot(HaveOccurred())
	client := httpclient.NewClient()
	client.Use(func(http.RoundTripper) http.RoundTripper {
		return roundTripFunc(func(r *http.Request) (*http.Response, error) {
			redirected := r.Clone(r.Context())
			redirected.URL.Scheme, redirected.URL.Host, redirected.Host = target.Scheme, target.Host, target.Host
			return http.DefaultTransport.RoundTrip(redirected)
		})
	})
	return client
}

func basic(site string) connection.JiraConnection {
	return connection.JiraConnection{URL: site, HTTPBasicAuth: types.HTTPBasicAuth{Authentication: types.Authentication{
		Username: types.EnvVar{ValueStatic: email}, Password: types.EnvVar{ValueStatic: apiToken},
	}}}
}

func bearer(site string) connection.JiraConnection {
	return connection.JiraConnection{URL: site, Bearer: types.EnvVar{ValueStatic: oauthTok}}
}

// recorder is a Jira stand-in that remembers the requests it served.
type recorder struct {
	mu       sync.Mutex
	requests []*http.Request
	bodies   []string
}

func (r *recorder) record(req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	req.Body = io.NopCloser(strings.NewReader(string(body)))
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests, r.bodies = append(r.requests, req), append(r.bodies, string(body))
}

func (r *recorder) last() (*http.Request, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests[len(r.requests)-1], r.bodies[len(r.bodies)-1]
}

func serve(handler http.HandlerFunc) (*httptest.Server, *recorder) {
	rec := &recorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		handler(w, r)
	}))
	DeferCleanup(server.Close)
	return server, rec
}

func myself(w http.ResponseWriter, _ *http.Request) {
	_, _ = io.WriteString(w, `{"accountId":"`+accountID+`","displayName":"Dev"}`)
}

var _ = Describe("Client authentication", func() {
	ctx := context.Background()

	It("sends basic auth to the site's REST API", func() {
		server, rec := serve(myself)
		client, err := jira.NewClient(ctx, basic(server.URL))
		Expect(err).ToNot(HaveOccurred())

		id, err := client.Account(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(id).To(Equal(accountID))
		request, _ := rec.last()
		Expect(request.URL.Path).To(Equal("/rest/api/3/myself"))
		Expect(request.Header.Get("Authorization")).To(Equal("Basic " + base64.StdEncoding.EncodeToString([]byte(email+":"+apiToken))))
		Expect(client.Site()).To(Equal(server.URL))
		Expect(client.BaseURL()).To(Equal(server.URL))
	})

	It("routes a basic connection with a cloud id through the Atlassian gateway", func() {
		server, rec := serve(myself)
		conn := basic("https://acme.atlassian.net")
		conn.CloudID = "cloud-9"
		client, err := jira.NewClient(ctx, conn, jira.WithHTTPClient(sendTo(server)))
		Expect(err).ToNot(HaveOccurred())
		Expect(client.Site()).To(Equal("https://acme.atlassian.net"))
		Expect(client.BaseURL()).To(Equal("https://api.atlassian.com/ex/jira/cloud-9"))

		_, err = client.Myself(ctx)
		Expect(err).ToNot(HaveOccurred())
		request, _ := rec.last()
		Expect(request.URL.Path).To(Equal("/ex/jira/cloud-9/rest/api/3/myself"))
	})

	Describe("OAuth bearer", func() {
		resources := func(body string) *httptest.Server {
			server, _ := serve(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/accessible-resources") {
					_, _ = io.WriteString(w, body)
					return
				}
				myself(w, r)
			})
			return server
		}
		classic := `{"id":"cloud-1","url":"https://acme.atlassian.net/","scopes":["read:jira-work"]}`
		granular := `{"id":"cloud-1","url":"https://acme.atlassian.net","scopes":["read:user:jira"]}`
		confluence := `{"id":"cloud-1","url":"https://acme.atlassian.net","scopes":["read:page:confluence"]}`
		one := `[` + classic + `]`
		two := `[` + classic + `,{"id":"cloud-2","url":"https://beta.atlassian.net","scopes":["read:issue:jira"]}]`

		It("discovers the only accessible site and sends the bearer header", func() {
			server, rec := serve(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/accessible-resources") {
					_, _ = io.WriteString(w, one)
					return
				}
				myself(w, r)
			})
			client, err := jira.NewClient(ctx, bearer(""), jira.WithHTTPClient(sendTo(server)))
			Expect(err).ToNot(HaveOccurred())
			Expect(client.Site()).To(Equal("https://acme.atlassian.net"))
			Expect(client.BaseURL()).To(Equal("https://api.atlassian.com/ex/jira/cloud-1"))

			_, err = client.Myself(ctx)
			Expect(err).ToNot(HaveOccurred())
			request, _ := rec.last()
			Expect(request.Header.Get("Authorization")).To(Equal("Bearer " + oauthTok))
			Expect(request.URL.Path).To(Equal("/ex/jira/cloud-1/rest/api/3/myself"))
		})

		It("narrows several sites by URL or cloud id", func() {
			server := resources(two)
			byURL, err := jira.NewClient(ctx, bearer("beta.atlassian.net"), jira.WithHTTPClient(sendTo(server)))
			Expect(err).ToNot(HaveOccurred())
			Expect(byURL.BaseURL()).To(HaveSuffix("/cloud-2"))

			conn := bearer("")
			conn.CloudID = "cloud-1"
			byID, err := jira.NewClient(ctx, conn, jira.WithHTTPClient(sendTo(server)))
			Expect(err).ToNot(HaveOccurred())
			Expect(byID.Site()).To(Equal("https://acme.atlassian.net"))
		})

		DescribeTable("discovers a distinct Jira site in a mixed response",
			func(body, cloudID string) {
				conn := bearer("")
				conn.CloudID = cloudID
				client, err := jira.NewClient(ctx, conn, jira.WithHTTPClient(sendTo(resources(body))))
				Expect(err).ToNot(HaveOccurred())
				Expect(client.CloudID()).To(Equal("cloud-1"))
				Expect(client.Site()).To(Equal("https://acme.atlassian.net"))
			},
			Entry("selected ID shared by Jira and Confluence", `[`+confluence+`,`+classic+`]`, "cloud-1"),
			Entry("duplicate Jira containers and a different Confluence site", `[`+classic+`,`+granular+`,`+
				`{"id":"cloud-2","url":"https://beta.atlassian.net","scopes":["read:page:confluence"]}]`, ""),
		)

		DescribeTable("refuses a selection that is not exactly one site",
			func(body string, conn connection.JiraConnection, message string) {
				_, err := jira.NewClient(ctx, conn, jira.WithHTTPClient(sendTo(resources(body))))
				Expect(err).To(MatchError(ContainSubstring(message)))
			},
			Entry("several sites, none selected", two, bearer(""), "multiple Jira OAuth sites"),
			Entry("the URL names an unreachable site", one, bearer("other.atlassian.net"), "not available to the OAuth credentials"),
			Entry("the URL names a Confluence-only site", `[`+confluence+`]`, bearer("acme"), "not available to the OAuth credentials"),
			Entry("no accessible site", `[]`, bearer(""), "not available to the OAuth credentials"),
		)
	})

	It("refuses an invalid connection before any request", func() {
		_, err := jira.NewClient(ctx, connection.JiraConnection{URL: "https://acme.atlassian.net"})
		Expect(err).To(MatchError(ContainSubstring("credentials require")))
	})

	DescribeTable("rejects an invalid authenticated endpoint before sending the request", func(endpoint, message string) {
		sent := false
		transport := httpclient.NewClient().Use(func(http.RoundTripper) http.RoundTripper {
			return roundTripFunc(func(*http.Request) (*http.Response, error) {
				sent = true
				return nil, nil
			})
		})
		client, err := jira.NewClient(ctx, basic("acme"), jira.WithHTTPClient(transport))
		Expect(err).ToNot(HaveOccurred())
		_, err = client.Request(ctx, jira.RequestOptions{URL: endpoint})
		Expect(sent).To(BeFalse())
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("cleartext remote host", "http://jira.example.com/rest/api/3/myself", "HTTPS"),
		Entry("cleartext remote host with loopback userinfo", "http://localhost@jira.example.com/rest/api/3/myself", "invalid Jira request URL"),
		Entry("another scheme", "ftp://localhost/myself", "HTTPS"),
		Entry("relative URL", "/myself", "invalid Jira request URL"),
	)
})

var _ = Describe("Client errors", func() {
	ctx := context.Background()

	It("redacts the credentials from a truncated error body", func() {
		basicHeader := base64.StdEncoding.EncodeToString([]byte(email + ":" + apiToken))
		server, _ := serve(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "bad credentials "+apiToken+" and "+basicHeader+" "+strings.Repeat("x", 10000)+" TAIL")
		})
		client, err := jira.NewClient(ctx, basic(server.URL))
		Expect(err).ToNot(HaveOccurred())

		_, err = client.Myself(ctx)
		Expect(err).To(HaveOccurred())
		message := err.Error()
		Expect(message).To(ContainSubstring("HTTP 401"))
		Expect(message).To(ContainSubstring("[REDACTED]"))
		Expect(message).ToNot(ContainSubstring(apiToken))
		Expect(message).ToNot(ContainSubstring(basicHeader))
		Expect(message).ToNot(ContainSubstring("TAIL"))
		Expect(len(message)).To(BeNumerically("<", 4096+200))
	})

	It("redacts a bearer token", func() {
		server, _ := serve(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/accessible-resources") {
				_, _ = io.WriteString(w, `[{"id":"c","url":"https://acme.atlassian.net","scopes":["read:jira-user"]}]`)
				return
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "token "+oauthTok+" rejected")
		})
		client, err := jira.NewClient(ctx, bearer(""), jira.WithHTTPClient(sendTo(server)))
		Expect(err).ToNot(HaveOccurred())
		_, err = client.Myself(ctx)
		Expect(err).To(MatchError(And(ContainSubstring("token [REDACTED] rejected"), Not(ContainSubstring(oauthTok)))))
	})

	DescribeTable("redacts a credential that straddles the error body limit", func(token string, conn connection.JiraConnection) {
		const limit = 4096
		filler := strings.Repeat("x", limit-12)
		server, _ := serve(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/accessible-resources") {
				_, _ = io.WriteString(w, `[{"id":"c","url":"https://acme.atlassian.net","scopes":["read:jira-user"]}]`)
				return
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, filler+token+" beyond the preview")
		})
		client, err := jira.NewClient(ctx, conn, jira.WithHTTPClient(sendTo(server)))
		Expect(err).ToNot(HaveOccurred())
		_, err = client.Myself(ctx)
		Expect(err).To(MatchError("jira GET /myself: HTTP 403: " + filler + "[REDACTED]"))
	},
		Entry("raw API token", apiToken, basic("acme")),
		Entry("encoded basic auth", base64.StdEncoding.EncodeToString([]byte(email+":"+apiToken)), basic("acme")),
		Entry("OAuth token", oauthTok, bearer("")),
	)
})

var _ = Describe("Client reads", func() {
	ctx := context.Background()

	It("follows a JQL search by its continuation token", func() {
		server, rec := serve(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				NextPageToken string `json:"nextPageToken"`
			}
			raw, _ := io.ReadAll(r.Body)
			Expect(json.Unmarshal(raw, &body)).To(Succeed())
			if body.NextPageToken == "" {
				_, _ = io.WriteString(w, `{"issues":[{"key":"ABC-1"},{"key":"ABC-2"}],"nextPageToken":"page-2","isLast":false}`)
				return
			}
			_, _ = io.WriteString(w, `{"issues":[{"key":"ABC-3"}],"isLast":true}`)
		})
		client, err := jira.NewClient(ctx, basic(server.URL))
		Expect(err).ToNot(HaveOccurred())

		var keys []string
		options := jira.SearchOptions{JQL: "project = ABC ORDER BY key", Fields: []string{"summary"}, Limit: 2}
		for {
			page, err := client.SearchPage(ctx, options)
			Expect(err).ToNot(HaveOccurred())
			for _, raw := range page.Issues {
				var issue struct{ Key string }
				Expect(json.Unmarshal(raw, &issue)).To(Succeed())
				keys = append(keys, issue.Key)
			}
			if page.IsLast != nil && *page.IsLast {
				break
			}
			options.After = page.NextPageToken
		}
		Expect(keys).To(Equal([]string{"ABC-1", "ABC-2", "ABC-3"}))

		request, body := rec.last()
		Expect(request.Method).To(Equal(http.MethodPost))
		Expect(request.URL.Path).To(Equal("/rest/api/3/search/jql"))
		Expect(request.Header.Get("Content-Type")).To(Equal("application/json"))
		Expect(body).To(MatchJSON(`{"jql":"project = ABC ORDER BY key","fields":["summary"],"maxResults":2,"nextPageToken":"page-2"}`))
	})

	It("refuses a search response without an issues array", func() {
		server, _ := serve(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"isLast":true}`) })
		client, err := jira.NewClient(ctx, basic(server.URL))
		Expect(err).ToNot(HaveOccurred())
		_, err = client.SearchPage(ctx, jira.SearchOptions{JQL: "project = ABC"})
		Expect(err).To(MatchError(ContainSubstring("no issues array")))
	})

	It("creates an issue from its fields and returns the created key", func() {
		server, rec := serve(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"10001","key":"ABC-7","self":"https://example.test/rest/api/3/issue/10001"}`)
		})
		client, err := jira.NewClient(ctx, basic(server.URL))
		Expect(err).ToNot(HaveOccurred())

		created, err := client.CreateIssue(ctx, map[string]any{"project": map[string]string{"key": "ABC"}, "summary": "Broken"})
		Expect(err).ToNot(HaveOccurred())
		Expect(created).To(Equal(jira.CreatedIssue{ID: "10001", Key: "ABC-7", Self: "https://example.test/rest/api/3/issue/10001"}))

		request, body := rec.last()
		Expect(request.Method).To(Equal(http.MethodPost))
		Expect(request.URL.Path).To(Equal("/rest/api/3/issue"))
		Expect(body).To(MatchJSON(`{"fields":{"project":{"key":"ABC"},"summary":"Broken"}}`))
	})

	It("updates an issue's fields", func() {
		server, rec := serve(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		client, err := jira.NewClient(ctx, basic(server.URL))
		Expect(err).ToNot(HaveOccurred())

		Expect(client.UpdateIssue(ctx, "ABC-7", map[string]any{"summary": "Fixed title"})).To(Succeed())
		request, body := rec.last()
		Expect(request.Method).To(Equal(http.MethodPut))
		Expect(request.URL.Path).To(Equal("/rest/api/3/issue/ABC-7"))
		Expect(body).To(MatchJSON(`{"fields":{"summary":"Fixed title"}}`))

		Expect(client.UpdateIssue(ctx, "", map[string]any{"summary": "x"})).To(MatchError(ContainSubstring("issue key is required")))
		Expect(client.UpdateIssue(ctx, "ABC-7", nil)).To(MatchError(ContainSubstring("fields are required")))
	})

	It("refuses to create an issue without fields or without a returned key", func() {
		server, _ := serve(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"id":"10001"}`) })
		client, err := jira.NewClient(ctx, basic(server.URL))
		Expect(err).ToNot(HaveOccurred())

		_, err = client.CreateIssue(ctx, nil)
		Expect(err).To(MatchError(ContainSubstring("fields are required")))
		_, err = client.CreateIssue(ctx, map[string]any{"summary": "Broken"})
		Expect(err).To(MatchError(ContainSubstring("no issue key")))
	})

	It("reads every comment across offset pages", func() {
		var starts []string
		server, _ := serve(func(w http.ResponseWriter, r *http.Request) {
			start, _ := strconv.Atoi(r.URL.Query().Get("startAt"))
			starts = append(starts, r.URL.Query().Get("startAt"))
			all := []string{`{"id":"1"}`, `{"id":"2"}`, `{"id":"3"}`}
			end := min(start+2, len(all))
			_, _ = io.WriteString(w, `{"total":3,"comments":[`+strings.Join(all[start:end], ",")+`]}`)
		})
		client, err := jira.NewClient(ctx, basic(server.URL))
		Expect(err).ToNot(HaveOccurred())

		comments, err := client.Comments(ctx, "ABC-1")
		Expect(err).ToNot(HaveOccurred())
		Expect(comments).To(HaveLen(3))
		Expect(starts).To(Equal([]string{"0", "2"}))
	})

	It("downloads an attachment's content with its checksum", func() {
		server, rec := serve(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("ETag", `"v1"`)
			_, _ = io.WriteString(w, "hello")
		})
		client, err := jira.NewClient(ctx, basic(server.URL))
		Expect(err).ToNot(HaveOccurred())

		var out strings.Builder
		result, err := client.DownloadAttachment(ctx, "10001", &out)
		Expect(err).ToNot(HaveOccurred())
		Expect(out.String()).To(Equal("hello"))
		Expect(result.SHA256).To(Equal("2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"))
		Expect(result.ETag).To(Equal(`"v1"`))
		Expect(result.Size).To(Equal(int64(5)))
		request, _ := rec.last()
		Expect(request.URL.Path).To(Equal("/rest/api/3/attachment/content/10001"))
		Expect(request.URL.Query().Get("redirect")).To(Equal("false"))
	})
})
