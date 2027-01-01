package git_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	mediaUUID    = "0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0"
	uploadSecret = "0123456789abcdef0123456789abcdef"
)

var _ = Describe("Attachments in Markdown", func() {
	DescribeTable("lists the repository's own", func(repository, hint, markdown string, want ...git.Attachment) {
		Expect(repoURL(repository, hint).Attachments(markdown)).To(Equal(want))
	},
		Entry("GitHub images and files, each once", "https://github.com/acme/widgets", "",
			"![a](https://github.com/user-attachments/assets/"+mediaUUID+")\n<img src=\"https://github.com/user-attachments/assets/"+mediaUUID+"\">\n[log](https://github.com/user-attachments/files/42/build.log).",
			git.Attachment{Link: "https://github.com/user-attachments/assets/" + mediaUUID, Name: mediaUUID},
			git.Attachment{Link: "https://github.com/user-attachments/files/42/build.log", Name: "build.log"}),
		Entry("older GitHub links of this repository only", "https://github.com/acme/widgets", "",
			"https://github.com/acme/widgets/files/7/a.txt https://github.com/other/private/files/8/b.txt",
			git.Attachment{Link: "https://github.com/acme/widgets/files/7/a.txt", Name: "a.txt"}),
		Entry("GitLab, relative and absolute", "https://gitlab.com/acme/cli.git", "",
			"![s](/uploads/"+uploadSecret+"/shot.png) https://gitlab.com/acme/cli/uploads/"+uploadSecret+"/log.txt https://gitlab.com/other/app/uploads/"+uploadSecret+"/no.txt https://gitlab.com/other/app/-/uploads/"+uploadSecret+"/no.txt https://gitlab.com/-/project/7/uploads/"+uploadSecret+"/no.txt",
			git.Attachment{Link: "/uploads/" + uploadSecret + "/shot.png", Name: "shot.png"},
			git.Attachment{Link: "https://gitlab.com/acme/cli/uploads/" + uploadSecret + "/log.txt", Name: "log.txt"}),
		Entry("Azure DevOps, with parentheses in the name", "https://dev.azure.com/acme/Platform/_git/rules", "",
			"[s](https://dev.azure.com/acme/Platform/_apis/git/repositories/rules/pullRequests/5/attachments/shot%20(1).png)",
			git.Attachment{Link: "https://dev.azure.com/acme/Platform/_apis/git/repositories/rules/pullRequests/5/attachments/shot%20(1).png", Name: "shot (1).png"}),
	)

	It("lists none of another Azure DevOps organization, project or repository", func() {
		rules := repoURL("https://dev.azure.com/acme/Platform/_git/rules", "")
		for _, source := range []string{"other/Platform/_apis/git/repositories/rules", "acme/Other/_apis/git/repositories/rules", "acme/Platform/_apis/git/repositories/other"} {
			Expect(rules.Attachments("https://dev.azure.com/"+source+"/pullRequests/5/attachments/shot.png")).To(BeEmpty(), source)
		}
	})

	It("lists links of a repository cloned over SSH", func() {
		Expect(repoURL("git@ssh.dev.azure.com:v3/acme/Platform/rules", "").Attachments(
			"https://dev.azure.com/acme/Platform/_apis/git/repositories/rules/pullRequests/5/attachments/shot.png")).To(HaveLen(1))
	})

	It("lists none for other links or a plain git remote", func() {
		Expect(repoURL("https://github.com/acme/widgets", "").Attachments("https://example.org/user-attachments/assets/" + mediaUUID)).To(BeEmpty())
		Expect(repoURL("https://git.example.org/acme/widgets.git", "").Attachments("/uploads/" + uploadSecret + "/a.png")).To(BeEmpty())
	})
})

var _ = Describe("Downloading attachments", func() {
	download := func(ctx context.Context, provider git.Provider, request git.AttachmentRequest) (string, error) {
		var out bytes.Buffer
		err := provider.(git.AttachmentReader).DownloadAttachment(ctx, request, &out)
		return out.String(), err
	}

	Describe("from GitHub", func() {
		const signed = "/media/12-" + mediaUUID + ".png"
		var (
			api     *fakeAPI
			request git.AttachmentRequest
			client  git.Provider
			body    string
		)
		BeforeEach(func() {
			body = `{"body_html":"<p><img src=\"{base}` + signed + `?jwt=signature\"></p>"}`
			routes := map[string]func(*http.Request) apiReply{
				"GET /repos/acme/widgets/pulls/5": func(r *http.Request) apiReply {
					Expect(r.Header.Get("Accept")).To(Equal("application/vnd.github.html+json"))
					return apiReply{Body: body}
				},
				"GET " + signed: reply("image"),
				"GET /user-attachments/files/42/build.log":  reply("log"),
				"GET /user-attachments/assets/" + mediaUUID: reply("public image"),
				"GET /user-attachments/files/43/redirect.txt": func(*http.Request) apiReply {
					return apiReply{Status: http.StatusFound, Headers: map[string]string{"Location": "http://example.org/"}}
				},
			}
			api = newFakeAPI(routes)
			client = providerClient(models.ConnectionTypeGithub, api.Server.URL, nil).Provider
			request = git.AttachmentRequest{Repository: repoURL(api.Server.URL+"/acme/widgets", models.ConnectionTypeGithub), PullRequest: 5,
				Link: api.Server.URL + "/user-attachments/assets/" + mediaUUID}
		})

		It("follows the signed address in the rendered body without sending the token to it", func(ctx SpecContext) {
			Expect(download(ctx, client, request)).To(Equal("image"))
			Expect(api.Calls()).To(HaveExactElements(
				HaveField("Authorization", "Bearer test-token"),
				And(HaveField("Path", signed), HaveField("Query", "jwt=signature"), HaveField("Authorization", ""))))
		})

		It("reads media the body does not show, or signs for another host, from its own link", func(ctx SpecContext) {
			for _, rendered := range []string{``, `<img src=\"https://evil.example.org/` + mediaUUID + `.png\">`} {
				body = `{"body_html":"` + rendered + `"}`
				Expect(download(ctx, client, request)).To(Equal("public image"))
			}
		})

		It("reads a file without credentials and reports one it is refused", func(ctx SpecContext) {
			request.Link = api.Server.URL + "/user-attachments/files/42/build.log"
			Expect(download(ctx, client, request)).To(Equal("log"))
			Expect(api.Calls()).To(HaveExactElements(HaveField("Authorization", "")))
			request.Link = api.Server.URL + "/user-attachments/files/41/private.log"
			_, err := download(ctx, client, request)
			Expect(err).To(MatchError(git.ErrAttachmentUnavailable))
		})

		It("keeps to HTTPS and to attachment links", func(ctx SpecContext) {
			request.Link = api.Server.URL + "/user-attachments/files/43/redirect.txt"
			_, err := download(ctx, client, request)
			Expect(err).To(MatchError(ContainSubstring("non-HTTPS")))
			before := len(api.Calls())
			for _, link := range []string{api.Server.URL + "/acme/widgets/settings", "https://example.org/user-attachments/files/1/a.txt",
				api.Server.URL + "/user-attachments/files/42/build.log?x=1", api.Server.URL + "/user-attachments/files/42/../../login"} {
				request.Link = link
				_, err := download(ctx, client, request)
				Expect(err).To(MatchError(git.ErrAttachmentUnavailable), link)
			}
			Expect(api.Calls()).To(HaveLen(before))
		})
	})

	It("reads a GitLab upload through the project's API", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET /api/v4/projects/acme%2Fcli/uploads/" + uploadSecret + "/shot.png": reply("image"),
		})
		client := providerClient(models.ConnectionTypeGitlab, api.Server.URL, nil).Provider
		request := git.AttachmentRequest{Repository: repoURL("https://gitlab.com/acme/cli.git", ""), Link: "/uploads/" + uploadSecret + "/shot.png"}
		Expect(download(ctx, client, request)).To(Equal("image"))
		request.Link = strings.Replace(request.Link, "shot", "gone", 1)
		_, err := download(ctx, client, request)
		Expect(err).To(MatchError(git.ErrAttachmentUnavailable))
	})

	It("reads an Azure DevOps attachment of the request's own pull request", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET /Platform/_apis/git/repositories/rules/pullRequests/5/attachments/shot.png": reply("image"),
		})
		client := providerClient(models.ConnectionTypeAzureDevops, api.Server.URL, nil).Provider
		request := git.AttachmentRequest{Repository: repoURL("https://dev.azure.com/acme/Platform/_git/rules", ""), PullRequest: 5,
			Link: "https://dev.azure.com/acme/Platform/_apis/git/repositories/" + mediaUUID + "/pullRequests/5/attachments/shot.png"}
		Expect(download(ctx, client, request)).To(Equal("image"))
		Expect(api.Calls()[0].Path).To(ContainSubstring("/repositories/rules/"))
		request.PullRequest = 6
		_, err := download(ctx, client, request)
		Expect(err).To(MatchError(git.ErrAttachmentUnavailable))
	})
})
