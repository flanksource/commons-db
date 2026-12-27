package git_test

import (
	"errors"
	"net/http"
	"sync/atomic"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	githubCheckRepo = "/repos/acme/rules"
	azureCheckPR    = "/acme/Platform/_apis/git/repositories/rules/pullrequests/5"
	gitlabCheckMR   = "/api/v4/projects/acme%2Frules/merge_requests/5"
	otherCheckSHA   = "abcdef0123456789abcdef0123456789abcdef01"
)

func checkWriter(api *fakeAPI, provider, apiPath string) git.PullRequestCheckWriter {
	GinkgoHelper()
	writer, ok := providerClient(provider, api.Server.URL+apiPath, nil).Provider.(git.PullRequestCheckWriter)
	Expect(ok).To(BeTrue())
	return writer
}

func checkWrites(api *fakeAPI) []apiCall {
	var writes []apiCall
	for _, call := range api.Calls() {
		if call.Method != http.MethodGet {
			writes = append(writes, call)
		}
	}
	return writes
}

var _ = Describe("writing pull request checks", func() {
	const name, summary, details = "ci/build", "Build status", "https://ci.example.test/build/5"
	check := git.PullRequestCheckOptions{Number: 5, HeadSHA: headSHA, Status: git.CommitStatus{
		Context: name, State: git.CommitStatePending, Description: summary, TargetURL: details,
	}}
	githubPR := reply(`{"number":5,"state":"open","head":{"ref":"topic","sha":"` + headSHA + `","repo":{"full_name":"fork/rules"}}}`)
	run := reply(`{"id":71,"name":"` + name + `","head_sha":"` + headSHA + `"}`)
	azureIterations := reply(`{"value":[{"id":2,"sourceRefCommit":{"commitId":"` + headSHA +
		`"}},{"id":1,"sourceRefCommit":{"commitId":"` + otherCheckSHA + `"}}]}`)

	It("creates a GitHub check run and updates the returned ID in the base repository", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET " + githubCheckRepo + "/pulls/5":         githubPR,
			"POST " + githubCheckRepo + "/check-runs":     run,
			"GET " + githubCheckRepo + "/check-runs/71":   run,
			"PATCH " + githubCheckRepo + "/check-runs/71": run,
		})
		writer := checkWriter(api, models.ConnectionTypeGithub, "")
		repo := repoURL("https://github.com/acme/rules", "")
		options := check
		options.Kind = git.PullRequestCheckRun
		result, err := writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.ID).To(BeEquivalentTo(71))
		options.CheckRunID = result.ID
		options.Status.State = git.CommitStateSuccess
		updated, err := writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(updated).To(Equal(result))

		output := map[string]any{"title": name, "summary": summary}
		writes := checkWrites(api)
		Expect(writes).To(HaveLen(2))
		Expect(writes[0].Method).To(Equal(http.MethodPost))
		Expect(writes[0].Body).To(Equal(map[string]any{"name": name, "head_sha": headSHA, "status": "queued", "details_url": details, "output": output}))
		Expect(writes[1].Method).To(Equal(http.MethodPatch))
		Expect(writes[1].Body).To(Equal(map[string]any{"status": "completed", "conclusion": "success", "details_url": details, "output": output}))
	})

	It("publishes an in-progress commit check and completes it with annotations", func(ctx SpecContext) {
		response := reply(`{"id":71,"external_id":"build:2","name":"ci/build","head_sha":"` + headSHA + `"}`)
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"POST " + githubCheckRepo + "/check-runs":     response,
			"GET " + githubCheckRepo + "/check-runs/71":   response,
			"PATCH " + githubCheckRepo + "/check-runs/71": response,
		})
		writer := checkWriter(api, models.ConnectionTypeGithub, "")
		repo := repoURL("https://github.com/acme/rules", "")
		options := check
		options.Number, options.Kind = 0, git.PullRequestCheckRun
		options.Run = &git.CheckRunOptions{ExternalID: "build:2", InProgress: true}
		result, err := writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		options.CheckRunID = result.ID
		options.Status.State = git.CommitStateFailure
		options.Run.InProgress = false
		options.Run.Annotations = []git.CheckAnnotation{{Path: "main.go", StartLine: 2, EndLine: 2, Level: "failure", Message: "missing value"}}
		_, err = writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		writes := checkWrites(api)
		Expect(writes[0].Body).To(HaveKeyWithValue("status", "in_progress"))
		Expect(writes[1].Body).To(HaveKeyWithValue("output", HaveKeyWithValue("annotations", HaveLen(1))))
		options.Run.ExternalID = "build:3"
		_, err = writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).To(HaveOccurred())
		Expect(checkWrites(api)).To(HaveLen(2))
	})

	It("publishes updated GitHub commit statuses under the same context and SHA", func(ctx SpecContext) {
		path := githubCheckRepo + "/statuses/" + headSHA
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET " + githubCheckRepo + "/pulls/5": githubPR,
			"POST " + path:                        reply(`{"id":33}`),
		})
		writer := checkWriter(api, models.ConnectionTypeGithub, "")
		repo := repoURL("https://github.com/acme/rules", "")
		options := check
		options.Kind = git.PullRequestCheckCommitStatus
		result, err := writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.ID).To(BeEquivalentTo(33))
		options.Status.State = git.CommitStateError
		_, err = writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		writes := checkWrites(api)
		Expect(writes).To(HaveLen(2))
		Expect(writes[0].Body).To(Equal(map[string]any{"state": "pending", "context": name, "description": summary, "target_url": details}))
		Expect(writes[1].Body).To(Equal(map[string]any{"state": "error", "context": name, "description": summary, "target_url": details}))
	})

	It("posts Azure updates to the PR iteration and rejects a stale evaluated head", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET " + azureCheckPR + "/iterations": azureIterations,
			"POST " + azureCheckPR + "/statuses":  reply(`{"id":52}`),
		})
		writer := checkWriter(api, models.ConnectionTypeAzureDevops, "/acme")
		repo := repoURL("https://dev.azure.com/acme/Platform/_git/rules", "")
		options := check
		options.Kind = git.PullRequestCheckAzureStatus
		result, err := writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.ID).To(BeEquivalentTo(52))
		options.Status.State = git.CommitStateFailure
		_, err = writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		options.HeadSHA = otherCheckSHA
		_, err = writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).To(MatchError(ContainSubstring("head")))

		writes := checkWrites(api)
		Expect(writes).To(HaveLen(2))
		for i, state := range []string{"pending", "failed"} {
			Expect(writes[i].Query).To(Equal("api-version=7.1"))
			Expect(writes[i].Body).To(Equal(map[string]any{"state": state, "iterationId": 2.0, "description": summary, "targetUrl": details,
				"context": map[string]any{"genre": "ci", "name": "build"}}))
		}
	})

	It("posts Azure updates to a superseded head's own iteration when allowed, but not to an unknown head", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET " + azureCheckPR + "/iterations": azureIterations,
			"POST " + azureCheckPR + "/statuses":  reply(`{"id":52}`),
		})
		writer := checkWriter(api, models.ConnectionTypeAzureDevops, "/acme")
		repo := repoURL("https://dev.azure.com/acme/Platform/_git/rules", "")
		options := check
		options.Kind, options.HeadSHA, options.AllowSupersededHead = git.PullRequestCheckAzureStatus, otherCheckSHA, true
		_, err := writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		options.HeadSHA = headSHA
		_, err = writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		options.HeadSHA = "ffffffffffffffffffffffffffffffffffffffff"
		_, err = writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).To(MatchError(ContainSubstring("head")))

		writes := checkWrites(api)
		Expect(writes).To(HaveLen(2))
		Expect([]any{writes[0].Body["iterationId"], writes[1].Body["iterationId"]}).To(Equal([]any{1.0, 2.0}))
	})

	It("posts an Azure PR-wide status when no SHA is supplied", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{"POST " + azureCheckPR + "/statuses": reply(`{"id":52}`)})
		writer := checkWriter(api, models.ConnectionTypeAzureDevops, "/acme")
		options := check
		options.Kind, options.HeadSHA = git.PullRequestCheckAzureStatus, ""
		_, err := writer.SetPullRequestCheck(ctx, repoURL("https://dev.azure.com/acme/Platform/_git/rules", ""), options)
		Expect(err).NotTo(HaveOccurred())
		Expect(api.Calls()).To(HaveLen(1))
		Expect(api.Calls()[0].Body).NotTo(HaveKey("iterationId"))
	})

	It("reads statuses for the current Azure iteration and the PR as a whole", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET " + azureCheckPR + "/iterations": azureIterations,
			"GET " + azureCheckPR + "/statuses": reply(`{"value":[{"id":3,"state":"succeeded","iterationId":1,"context":{"name":"build"}},
				{"id":2,"state":"pending","iterationId":2,"context":{"name":"build"}},
				{"id":1,"state":"succeeded","context":{"name":"author"}}]}`),
			"GET /acme/_apis/projects/Platform":           reply(`{"id":"project-id"}`),
			"GET /acme/Platform/_apis/policy/evaluations": reply(`{"value":[]}`),
			"GET " + azureCheckPR + "/reviewers":          reply(`{"value":[]}`),
		})
		provider := providerClient(models.ConnectionTypeAzureDevops, api.Server.URL+"/acme", nil).Provider
		reader := provider.(git.PullRequestChecksReader)
		repo := repoURL("https://dev.azure.com/acme/Platform/_git/rules", "")
		checks, err := reader.PullRequestChecks(ctx, repo, git.PullRequest{Number: 5, HeadSHA: headSHA})
		Expect(err).NotTo(HaveOccurred())
		Expect(checks).To(ConsistOf(git.PullRequestCheck{Name: "build", State: "pending"}, git.PullRequestCheck{Name: "author", State: "success"}))
	})

	It("reads an Azure status without a state, which is how Azure reports a queued check, as pending", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET " + azureCheckPR + "/iterations":         azureIterations,
			"GET " + azureCheckPR + "/statuses":           reply(`{"value":[{"id":1,"iterationId":2,"description":"Coverage status check queued","context":{"genre":"lint","name":"codecoverage"}}]}`),
			"GET /acme/_apis/projects/Platform":           reply(`{"id":"project-id"}`),
			"GET /acme/Platform/_apis/policy/evaluations": reply(`{"value":[]}`),
			"GET " + azureCheckPR + "/reviewers":          reply(`{"value":[]}`),
		})
		reader := providerClient(models.ConnectionTypeAzureDevops, api.Server.URL+"/acme", nil).Provider.(git.PullRequestChecksReader)
		checks, err := reader.PullRequestChecks(ctx, repoURL("https://dev.azure.com/acme/Platform/_git/rules", ""), git.PullRequest{Number: 5, HeadSHA: headSHA})
		Expect(err).NotTo(HaveOccurred())
		Expect(checks).To(Equal([]git.PullRequestCheck{{Name: "lint/codecoverage", State: "pending"}}))
	})

	It("updates a GitLab pipeline in the fork with the MR source ref and preserves conflicts", func(ctx SpecContext) {
		var conflict atomic.Bool
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET " + gitlabCheckMR: reply(`{"iid":5,"state":"opened","source_branch":"feature/build","sha":"` + headSHA + `","source_project_id":42,"target_project_id":7}`),
			"POST /api/v4/projects/42/statuses/" + headSHA: func(*http.Request) apiReply {
				if conflict.Load() {
					return apiReply{Status: http.StatusConflict, Body: `{"message":"update in progress"}`}
				}
				return apiReply{Status: http.StatusCreated, Body: `{"id":81}`}
			},
		})
		writer := checkWriter(api, models.ConnectionTypeGitlab, "")
		repo := repoURL("https://gitlab.example.test/acme/rules", models.ConnectionTypeGitlab)
		options := check
		options.Kind, options.PipelineID = git.PullRequestCheckCommitStatus, 43
		result, err := writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.ID).To(BeEquivalentTo(81))
		options.Status.State = git.CommitStateSuccess
		_, err = writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		writes := checkWrites(api)
		Expect(writes).To(HaveLen(2))
		for i, state := range []string{"pending", "success"} {
			Expect(writes[i].Body).To(Equal(map[string]any{"state": state, "name": name, "ref": "feature/build", "pipeline_id": 43.0,
				"description": summary, "target_url": details}))
		}
		conflict.Store(true)
		_, err = writer.SetPullRequestCheck(ctx, repo, options)
		var apiErr *git.APIError
		Expect(errors.As(err, &apiErr)).To(BeTrue())
		Expect(apiErr.StatusCode).To(Equal(http.StatusConflict))
	})

	It("reports a GitLab external check by configured ID on the target MR", func(ctx SpecContext) {
		var conflict atomic.Bool
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"POST " + gitlabCheckMR + "/status_check_responses": func(*http.Request) apiReply {
				if conflict.Load() {
					return apiReply{Status: http.StatusConflict, Body: `{"message":"SHA does not match source branch HEAD"}`}
				}
				return apiReply{Status: http.StatusCreated, Body: `{}`}
			},
		})
		writer := checkWriter(api, models.ConnectionTypeGitlab, "")
		repo := repoURL("https://gitlab.example.test/acme/rules", models.ConnectionTypeGitlab)
		options := git.PullRequestCheckOptions{Number: 5, HeadSHA: headSHA, Kind: git.PullRequestCheckExternalStatus,
			ExternalCheckID: 22, Status: git.CommitStatus{State: git.CommitStatePending}}
		result, err := writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.ID).To(BeEquivalentTo(22))
		options.Status.State = git.CommitStateSuccess
		_, err = writer.SetPullRequestCheck(ctx, repo, options)
		Expect(err).NotTo(HaveOccurred())
		conflict.Store(true)
		options.HeadSHA = otherCheckSHA
		_, err = writer.SetPullRequestCheck(ctx, repo, options)
		var apiErr *git.APIError
		Expect(errors.As(err, &apiErr)).To(BeTrue())
		Expect(apiErr.StatusCode).To(Equal(http.StatusConflict))
		calls := api.Calls()
		Expect(calls).To(HaveLen(3))
		for i, state := range []string{"pending", "passed"} {
			Expect(calls[i].Body).To(Equal(map[string]any{"status": state, "sha": headSHA, "external_status_check_id": 22.0}))
		}
		Expect(calls[2].Body["sha"]).To(Equal(otherCheckSHA))
	})

	DescribeTable("rejects an unrelated GitHub run before patching it", func(ctx SpecContext, runName, runSHA string) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET " + githubCheckRepo + "/pulls/5":       githubPR,
			"GET " + githubCheckRepo + "/check-runs/71": reply(`{"id":71,"name":"` + runName + `","head_sha":"` + runSHA + `"}`),
		})
		options := check
		options.Kind, options.CheckRunID = git.PullRequestCheckRun, 71
		writer := checkWriter(api, models.ConnectionTypeGithub, "")
		_, err := writer.SetPullRequestCheck(ctx, repoURL("https://github.com/acme/rules", ""), options)
		Expect(err).To(MatchError(ContainSubstring("check run 71")))
		Expect(checkWrites(api)).To(BeEmpty())
	},
		Entry("different name", "ci/other", headSHA),
		Entry("different SHA", name, otherCheckSHA),
	)

	DescribeTable("rejects malformed options before calling the provider", func(ctx SpecContext, mutate func(*git.PullRequestCheckOptions), message string) {
		api := newFakeAPI(nil)
		writer := checkWriter(api, models.ConnectionTypeGithub, "")
		options := check
		options.Kind = git.PullRequestCheckRun
		mutate(&options)
		_, err := writer.SetPullRequestCheck(ctx, repoURL("https://github.com/acme/rules", ""), options)
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(api.Calls()).To(BeEmpty())
	},
		Entry("no PR number", func(o *git.PullRequestCheckOptions) { o.Number = 0 }, "pull request number"),
		Entry("no kind", func(o *git.PullRequestCheckOptions) { o.Kind = "" }, "kind"),
		Entry("unsupported kind", func(o *git.PullRequestCheckOptions) { o.Kind = git.PullRequestCheckExternalStatus }, "kind"),
		Entry("invalid SHA", func(o *git.PullRequestCheckOptions) { o.HeadSHA = "topic" }, "head SHA"),
		Entry("missing context", func(o *git.PullRequestCheckOptions) { o.Status.Context = " " }, "context"),
		Entry("unknown state", func(o *git.PullRequestCheckOptions) { o.Status.State = "done" }, "state"),
		Entry("negative check run ID", func(o *git.PullRequestCheckOptions) { o.CheckRunID = -1 }, "check run ID"),
		Entry("pipeline ID on a check run", func(o *git.PullRequestCheckOptions) { o.PipelineID = 1 }, "pipeline ID"),
	)
})
