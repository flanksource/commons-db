package connection

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

func jiraBasic(url, user, token string) JiraConnection {
	return JiraConnection{URL: url, HTTPBasicAuth: types.HTTPBasicAuth{Authentication: types.Authentication{
		Username: types.EnvVar{ValueStatic: user}, Password: types.EnvVar{ValueStatic: token},
	}}}
}

func jiraBearer(url, token string) JiraConnection {
	return JiraConnection{URL: url, Bearer: types.EnvVar{ValueStatic: token}}
}

var _ = Describe("JiraConnection.Hydrate", func() {
	stored := func(mutate func(*models.Connection)) *models.Connection {
		conn := &models.Connection{
			Name: "tracker", Type: models.ConnectionTypeJira, URL: "https://acme.atlassian.net",
			Username: "dev@example.com", Password: "api-token", Properties: types.JSONStringMap{"cloudID": "cloud-1"},
		}
		if mutate != nil {
			mutate(conn)
		}
		return conn
	}

	It("fills an empty connection from the referenced basic-auth connection", func() {
		conn := JiraConnection{ConnectionName: "connection://tracker"}
		Expect(conn.Hydrate(newStubContext(stored(nil)))).To(Succeed())

		expected := jiraBasic("https://acme.atlassian.net", "dev@example.com", "api-token")
		expected.ConnectionName, expected.CloudID = "connection://tracker", "cloud-1"
		Expect(conn).To(Equal(expected))
		Expect(conn.Validate()).To(Succeed())
	})

	It("reads a stored bearer from the bearer property, as an http connection does", func() {
		reference := stored(func(c *models.Connection) {
			c.Username, c.Password, c.URL = "", "", ""
			c.Properties = types.JSONStringMap{"bearer": "oauth-token"}
		})
		conn := JiraConnection{ConnectionName: "connection://tracker"}
		Expect(conn.Hydrate(newStubContext(reference))).To(Succeed())
		Expect(conn.Bearer.ValueStatic).To(Equal("oauth-token"))
		Expect(conn.HTTPBasicAuth.IsEmpty()).To(BeTrue())
		Expect(conn.Validate()).To(Succeed())
	})

	It("keeps credentials the caller set rather than mixing in the stored shape", func() {
		conn := jiraBearer("", "caller-token")
		conn.ConnectionName = "connection://tracker"
		Expect(conn.Hydrate(newStubContext(stored(nil)))).To(Succeed())
		Expect(conn.Bearer.ValueStatic).To(Equal("caller-token"))
		Expect(conn.HTTPBasicAuth.IsEmpty()).To(BeTrue())
		Expect(conn.URL).To(Equal("https://acme.atlassian.net"))
	})

	It("names the type of a referenced connection that is not jira", func() {
		conn := JiraConnection{ConnectionName: "connection://tracker"}
		err := conn.Hydrate(newStubContext(stored(func(c *models.Connection) { c.Type = models.ConnectionTypeHTTP })))
		Expect(err).To(MatchError(And(ContainSubstring("tracker"), ContainSubstring("has type http"), ContainSubstring("expected jira"))))
	})

	It("fails when the referenced connection does not exist", func() {
		conn := JiraConnection{ConnectionName: "connection://missing"}
		Expect(conn.Hydrate(newStubContext(nil))).To(MatchError(ContainSubstring("connection[connection://missing] not found")))
	})
})

var _ = DescribeTable("JiraConnection.Validate",
	func(conn JiraConnection, message string) {
		err := conn.Validate()
		if message == "" {
			Expect(err).ToNot(HaveOccurred())
			return
		}
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
	Entry("basic auth on https", jiraBasic("https://acme.atlassian.net", "dev@example.com", "t"), ""),
	Entry("a bare site name", jiraBasic("acme", "dev@example.com", "t"), ""),
	Entry("http on localhost", jiraBasic("http://localhost:8080", "dev@example.com", "t"), ""),
	Entry("http on loopback v6", jiraBasic("http://[::1]:8080", "dev@example.com", "t"), ""),
	Entry("bearer discovering its site", jiraBearer("", "oauth-token"), ""),
	Entry("bearer with a site", jiraBearer("https://acme.atlassian.net", "oauth-token"), ""),
	Entry("no credentials", JiraConnection{URL: "https://acme.atlassian.net"}, "credentials require"),
	Entry("both credential shapes", func() JiraConnection {
		conn := jiraBasic("https://acme.atlassian.net", "dev@example.com", "t")
		conn.Bearer = types.EnvVar{ValueStatic: "oauth-token"}
		return conn
	}(), "not both"),
	Entry("a token without a username", jiraBasic("https://acme.atlassian.net", "", "t"), "requires a username"),
	Entry("a username without a token", jiraBasic("https://acme.atlassian.net", "dev@example.com", ""), "requires an API token"),
	Entry("basic auth without a site", jiraBasic("", "dev@example.com", "t"), "site is required"),
	Entry("http on a remote host", jiraBasic("http://acme.atlassian.net", "dev@example.com", "t"), "requires HTTPS"),
	Entry("a site with a query", jiraBasic("https://acme.atlassian.net?x=1", "dev@example.com", "t"), "invalid Jira site URL"),
	Entry("a site with embedded credentials", jiraBasic("https://u:p@acme.atlassian.net", "dev@example.com", "t"), "invalid Jira site URL"),
	Entry("a bearer with whitespace", jiraBearer("", "oauth token"), "invalid characters"),
	Entry("a secret reference counts as set", func() JiraConnection {
		conn := jiraBasic("secret://jira/site", "dev@example.com", "")
		conn.Password = types.EnvVar{ValueFrom: &types.EnvVarSource{SecretKeyRef: &types.SecretKeySelector{Key: "token"}}}
		return conn
	}(), ""),
)

var _ = It("JiraConnection.ValidateResolved refuses a reference nobody hydrated", func() {
	conn := jiraBearer("https://acme.atlassian.net", "")
	conn.Bearer = types.EnvVar{ValueFrom: &types.EnvVarSource{SecretKeyRef: &types.SecretKeySelector{Key: "token"}}}
	Expect(conn.Validate()).To(Succeed())
	Expect(conn.ValidateResolved()).To(MatchError(ContainSubstring("bearer is an unresolved reference")))
})

var _ = Describe("JiraConnection.Site", func() {
	DescribeTable("normalizes the site",
		func(raw, expected string) {
			site, err := JiraConnection{URL: raw}.Site()
			Expect(err).ToNot(HaveOccurred())
			Expect(site).To(Equal(expected))
		},
		Entry("a bare name", "acme", "https://acme.atlassian.net"),
		Entry("a host", "jira.example.com", "https://jira.example.com"),
		Entry("a trailing slash", "https://acme.atlassian.net/", "https://acme.atlassian.net"),
		Entry("a context path", "https://jira.example.com/jira/", "https://jira.example.com/jira"),
	)
})
