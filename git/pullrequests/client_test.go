package pullrequests_test

import (
	"errors"

	"github.com/flanksource/clicky/cache/collection"
	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/pullrequests"
	"github.com/flanksource/commons-db/git/pullrequests/pullrequeststest"
	"github.com/flanksource/commons-db/models"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("pull request client", func() {
	It("serves a held pull request from L0 and reads an unheld one from the provider once", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{History: 1})
		client := w.Client(ctx)
		w.Provider.ResetCalls()

		held, err := client.Get(ctx, 2)
		Expect(err).ToNot(HaveOccurred())
		Expect(held.Title).To(Equal("change"))
		_, gets := w.Provider.Calls()
		Expect(gets).To(BeEmpty())

		old := w.pull(5, git.PullRequestMerged, "a")
		old.ClosedAt = old.ClosedAt.AddDate(-1, 0, 0)
		w.Provider.Set(old)
		w.SetRef("refs/pull/5/head", w.commits["a"])
		for range 2 {
			read, err := client.Get(ctx, 5)
			Expect(err).ToNot(HaveOccurred())
			Expect(read.State).To(Equal(git.PullRequestMerged))
			Expect(read.Refs).To(Equal(w.commits["a"] + "/"))
		}
		_, gets = w.Provider.Calls()
		Expect(gets).To(Equal([]int{5}))
	})

	It("reports a pull request the provider does not know as not found", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		_, err := w.Client(ctx).Get(ctx, 404)
		Expect(errors.Is(err, collection.ErrNotFound)).To(BeTrue(), "%v", err)
	})

	It("reads a pull request from the provider on Read and stores what it read", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		client := w.Client(ctx)
		renamed := w.pull(2, git.PullRequestOpen, "b")
		renamed.Title = "renamed"
		w.Provider.Set(renamed)

		read, err := client.Read(ctx, 2)
		Expect(err).ToNot(HaveOccurred())
		Expect(read.Title).To(Equal("renamed"))
		held, err := client.Get(ctx, 2)
		Expect(err).ToNot(HaveOccurred())
		Expect(held.Title).To(Equal("renamed"))
	})

	DescribeTable("judges a fork by the provider's name for the head repository",
		func(ctx SpecContext, repository, head string, fork bool) {
			f := pullrequeststest.New(GinkgoT(), pullrequeststest.Options{Repository: repository})
			f.Provider.Set(git.PullRequest{Number: 7, State: git.PullRequestOpen, Base: "main", HeadRepository: head})
			read, err := f.Client(ctx).Get(ctx, 7)
			Expect(err).ToNot(HaveOccurred())
			Expect(read.Fork).To(Equal(fork))
		},
		Entry("a head in the repository", "acme/rules", "acme/rules", false),
		Entry("a head named in another case", "acme/rules", "ACME/Rules", false),
		Entry("an Azure head in the project's own repository", "Acme/Rules_Base", "acme/rules_base", false),
		Entry("a head in a fork", "acme/rules", "mallory/rules", true),
		Entry("a head whose fork is gone", "acme/rules", "", true),
	)

	It("passes provider calls through with the pull request they act on", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		w.Provider.With(func(p *pullrequeststest.Provider) {
			p.Labels[2] = []string{"oipa-test"}
			p.Activity[2] = []git.PullRequestActivity{{Kind: git.PullRequestComment, Body: "LGTM"}}
			p.Review[2] = git.PullRequestReview{Reviewers: []git.PullRequestReviewer{{Name: "Ada", Vote: 10}}}
			p.ChecksFunc = func(pull git.PullRequest) ([]git.PullRequestCheck, error) {
				return []git.PullRequestCheck{{Name: "build", State: "success"}}, nil
			}
		})
		client := w.Client(ctx)
		pull, err := client.Get(ctx, 2)
		Expect(err).ToNot(HaveOccurred())

		Expect(client.Labels(ctx, 2)).To(Equal([]string{"oipa-test"}))
		Expect(client.Activity(ctx, 2)).To(HaveExactElements(HaveField("Body", "LGTM")))
		Expect(client.Review(ctx, 2)).To(HaveField("Reviewers", HaveExactElements(HaveField("Name", "Ada"))))
		Expect(client.Checks(ctx, pull.PullRequest)).To(HaveExactElements(HaveField("Name", "build")))
		Expect(client.SetStatus(ctx, 2, pull.HeadSHA, git.CommitStatus{State: git.CommitStateSuccess, Context: "oipa"})).To(Succeed())
		Expect(client.Comment(ctx, 2, "passed")).To(ContainSubstring("/pull/2"))
		statuses, comments := w.Provider.Recorded()
		Expect(statuses).To(Equal([]pullrequeststest.Status{{SHA: pull.HeadSHA, Status: git.CommitStatus{State: git.CommitStateSuccess, Context: "oipa"}}}))
		Expect(comments).To(Equal([]pullrequeststest.Comment{{Number: 2, Body: "passed"}}))
		Expect(w.Provider.PullStatuses).To(BeEmpty(), "only Azure DevOps has pull request statuses")

		metadata, err := client.Metadata(ctx, pull.PullRequest, "base")
		Expect(err).ToNot(HaveOccurred())
		Expect(metadata.BaseSHA).To(Equal("base"))
	})

	It("edits a comment its activity lists", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		client := w.Client(ctx)
		url, err := client.Comment(ctx, 2, "running")
		Expect(err).ToNot(HaveOccurred())
		activity, err := client.Activity(ctx, 2)
		Expect(err).ToNot(HaveOccurred())
		Expect(activity).To(HaveExactElements(And(HaveField("Body", "running"), HaveField("URL", url))))

		Expect(client.EditComment(ctx, 2, git.PullRequestCommentEdit{ID: activity[0].ID, Body: "passed"})).To(Succeed())

		_, comments := w.Provider.Recorded()
		Expect(comments).To(Equal([]pullrequeststest.Comment{{Number: 2, Body: "passed"}}))
	})

	It("posts an Azure status on both the commit and the pull request, even when one is refused", func(ctx SpecContext) {
		f := pullrequeststest.New(GinkgoT(), pullrequeststest.Options{ProviderType: models.ConnectionTypeAzureDevops})
		f.Provider.Set(git.PullRequest{Number: 7, State: git.PullRequestOpen, Base: "main", HeadSHA: "head"})
		status := git.CommitStatus{State: git.CommitStatePending, Context: "oipa"}
		client := f.Client(ctx)

		Expect(client.SetStatus(ctx, 7, "head", status)).To(Succeed())
		f.Provider.With(func(p *pullrequeststest.Provider) { p.StatusErr = errors.New("commit refused") })
		Expect(client.SetStatus(ctx, 7, "head", status)).To(And(MatchError(ContainSubstring("commit refused")),
			MatchError(pullrequests.ErrCommitStatus), Not(MatchError(pullrequests.ErrPullRequestStatus))))
		f.Provider.With(func(p *pullrequeststest.Provider) {
			p.StatusErr, p.PullStatusErr = nil, errors.New("pull request refused")
		})
		Expect(client.SetStatus(ctx, 7, "head", status)).To(And(MatchError(ContainSubstring("pull request refused")),
			MatchError(pullrequests.ErrPullRequestStatus), Not(MatchError(pullrequests.ErrCommitStatus))))

		check := git.PullRequestCheckOptions{Number: 7, Kind: git.PullRequestCheckAzureStatus, HeadSHA: "head", Status: status, AllowSupersededHead: true}
		statuses, _ := f.Provider.Recorded()
		Expect(statuses).To(HaveLen(3))
		Expect(f.Provider.PullStatuses).To(Equal([]git.PullRequestCheckOptions{check, check, check}))
	})

	DescribeTable("posts no status without the commit it was evaluated on", func(ctx SpecContext, sha string) {
		f := pullrequeststest.New(GinkgoT(), pullrequeststest.Options{ProviderType: models.ConnectionTypeAzureDevops})
		Expect(f.Client(ctx).SetStatus(ctx, 7, sha, git.CommitStatus{State: git.CommitStateSuccess, Context: "oipa"})).
			To(MatchError(ContainSubstring("needs a commit sha")))
		statuses, _ := f.Provider.Recorded()
		Expect(statuses).To(BeEmpty())
		Expect(f.Provider.PullStatuses).To(BeEmpty())
	},
		Entry("empty", ""),
		Entry("blank", " "),
	)

	It("refuses capabilities the provider lacks, except review state outside Azure DevOps", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		repo, err := w.Repository()
		Expect(err).ToNot(HaveOccurred())
		client := &pullrequests.Client{Reader: w.Collection.Scope(w.Scope), Scope: w.Scope,
			Repo: &git.Repository{URL: repo.URL, Provider: struct{ git.Provider }{w.Provider}}}

		_, err = client.Labels(ctx, 2)
		Expect(err).To(MatchError(ContainSubstring("does not expose pull request labels")))
		_, err = client.Checks(ctx, git.PullRequest{Number: 2})
		Expect(err).To(MatchError(ContainSubstring("does not expose pull request checks")))
		Expect(client.Review(ctx, 2)).To(BeNil())

		client.Repo.URL.Provider = models.ConnectionTypeAzureDevops
		_, err = client.Review(ctx, 2)
		Expect(err).To(MatchError(ContainSubstring("does not expose pull request review state")))
	})

	It("opens a client over the scope's repository and provider", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		client := w.Client(ctx)
		Expect(client.Scope).To(Equal(w.Scope))
		Expect(client.Repo.Provider).To(BeIdenticalTo(w.Provider))
	})
})
