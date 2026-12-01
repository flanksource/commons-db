package git_test

import (
	"net/http"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Azure pull request review", func() {
	It("reports blocking policy failures, their build, and missing required reviewer votes", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET /acme/_apis/projects/Platform":                                        reply(`{"id":"11111111-1111-1111-1111-111111111111"}`),
			"GET /acme/Platform/_apis/policy/evaluations":                              reply(`{"count":2,"value":[{"evaluationId":"build","status":"rejected","configuration":{"id":4,"isBlocking":true,"isEnabled":true,"type":{"displayName":"Build"},"settings":{"displayName":"PR validation"}},"context":{"buildId":126932}},{"evaluationId":"review","status":"rejected","configuration":{"id":5,"isBlocking":true,"isEnabled":true,"type":{"displayName":"Minimum number of reviewers"},"settings":{"minimumApproverCount":2}}}]}`),
			"GET /acme/Platform/_apis/git/repositories/rules/pullrequests/9/reviewers": reply(`{"count":2,"value":[{"id":"r1","displayName":"Ada","isRequired":true,"vote":0},{"id":"r2","displayName":"Lin","isRequired":false,"vote":10}]}`),
		})
		provider := providerClient(models.ConnectionTypeAzureDevops, api.Server.URL+"/acme", nil).Provider
		review, err := provider.(git.PullRequestReviewReader).PullRequestReview(ctx, repoURL("https://dev.azure.com/acme/Platform/_git/rules", ""), 9)
		Expect(err).ToNot(HaveOccurred())
		Expect(review).To(Equal(git.PullRequestReview{
			Policies: []git.PullRequestPolicy{
				{ID: 4, Name: "PR validation", Status: "rejected", Required: true, BuildID: 126932, URL: "https://dev.azure.com/acme/Platform/_build/results?buildId=126932&view=results"},
				{ID: 5, Name: "Minimum number of reviewers", Status: "rejected", Required: true, MinimumApproverCount: 2},
			},
			Reviewers: []git.PullRequestReviewer{
				{ID: "r1", Name: "Ada", Required: true, Vote: 0},
				{ID: "r2", Name: "Lin", Required: false, Vote: 10},
			},
		}))
		Expect(api.Calls()[1].Query).To(ContainSubstring("artifactId=vstfs%3A%2F%2F%2FCodeReview%2FCodeReviewId%2F11111111-1111-1111-1111-111111111111%2F9"))
	})

	It("reads each reviewer's login, avatar and group, and the reviewers and files a required reviewers policy names", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET /acme/_apis/projects/Platform": reply(`{"id":"33333333-3333-3333-3333-333333333333"}`),
			"GET /acme/Platform/_apis/policy/evaluations": reply(`{"value":[{"status":"queued","configuration":{"id":6,"isBlocking":true,"isEnabled":true,
				"type":{"id":"fd2167ab-b0be-447a-8ec8-39368250530e","displayName":"Required reviewers"},
				"settings":{"requiredReviewerIds":["team-id"],"filenamePatterns":["/rules/*"]}}}]}`),
			"GET /acme/Platform/_apis/git/repositories/rules/pullrequests/9/reviewers": reply(`{"value":[
				{"id":"team-id","displayName":"Rules team","isContainer":true,"isRequired":true,"vote":0},
				{"id":"r2","displayName":"Lin","uniqueName":"lin@example.com","imageUrl":"https://avatars.example/lin","vote":10}]}`),
		})
		provider := providerClient(models.ConnectionTypeAzureDevops, api.Server.URL+"/acme", nil).Provider
		review, err := provider.(git.PullRequestReviewReader).PullRequestReview(ctx, repoURL("https://dev.azure.com/acme/Platform/_git/rules", ""), 9)
		Expect(err).ToNot(HaveOccurred())
		Expect(review).To(Equal(git.PullRequestReview{
			Policies: []git.PullRequestPolicy{{ID: 6, Name: "Required reviewers", Status: "queued", Required: true, RequiredReviewers: true,
				RequiredReviewerIDs: []string{"team-id"}, FilenamePatterns: []string{"/rules/*"}}},
			Reviewers: []git.PullRequestReviewer{
				{ID: "team-id", Name: "Rules team", Group: true, Required: true},
				{ID: "r2", Name: "Lin", Login: "lin@example.com", AvatarURL: "https://avatars.example/lin", Vote: 10},
			},
		}))
	})

	It("reports a build policy whose build Azure has not queued, marked by build id 0, without a build", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET /acme/_apis/projects/Platform":                                        reply(`{"id":"33333333-3333-3333-3333-333333333333"}`),
			"GET /acme/Platform/_apis/policy/evaluations":                              reply(`{"value":[{"status":"queued","configuration":{"id":68,"isBlocking":true,"isEnabled":true,"type":{"displayName":"Build"},"settings":{"displayName":"PR validation"}},"context":{"buildId":0,"isExpired":true}}]}`),
			"GET /acme/Platform/_apis/git/repositories/rules/pullrequests/9/reviewers": reply(`{"value":[]}`),
		})
		provider := providerClient(models.ConnectionTypeAzureDevops, api.Server.URL+"/acme", nil).Provider
		review, err := provider.(git.PullRequestReviewReader).PullRequestReview(ctx, repoURL("https://dev.azure.com/acme/Platform/_git/rules", ""), 9)
		Expect(err).ToNot(HaveOccurred())
		Expect(review.Policies).To(Equal([]git.PullRequestPolicy{{ID: 68, Name: "PR validation", Status: "queued", Required: true}}))
	})

	It("refuses a negative build id", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET /acme/_apis/projects/Platform":           reply(`{"id":"44444444-4444-4444-4444-444444444444"}`),
			"GET /acme/Platform/_apis/policy/evaluations": reply(`{"value":[{"status":"queued","configuration":{"id":68,"isBlocking":true,"isEnabled":true,"type":{"displayName":"Build"}},"context":{"buildId":-1}}]}`),
		})
		provider := providerClient(models.ConnectionTypeAzureDevops, api.Server.URL+"/acme", nil).Provider
		_, err := provider.(git.PullRequestReviewReader).PullRequestReview(ctx, repoURL("https://dev.azure.com/acme/Platform/_git/rules", ""), 9)
		Expect(err).To(MatchError(ContainSubstring(`policy 68: invalid build id "-1"`)))
	})

	It("reads the project id once per organization and project", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET /acme/_apis/projects/Platform":                                        reply(`{"id":"22222222-2222-2222-2222-222222222222"}`),
			"GET /acme/Platform/_apis/policy/evaluations":                              reply(`{"value":[]}`),
			"GET /acme/Platform/_apis/git/repositories/rules/pullrequests/9/reviewers": reply(`{"value":[]}`),
		})
		repo := repoURL("https://dev.azure.com/acme/Platform/_git/rules", "")
		for range 2 {
			provider := providerClient(models.ConnectionTypeAzureDevops, api.Server.URL+"/acme", nil).Provider
			_, err := provider.(git.PullRequestReviewReader).PullRequestReview(ctx, repo, 9)
			Expect(err).ToNot(HaveOccurred())
		}
		projects := 0
		for _, call := range api.Calls() {
			if call.Path == "/acme/_apis/projects/Platform" {
				projects++
			}
		}
		Expect(projects).To(Equal(1))
	})
})
