package search_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/search"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	repoURL          = "https://github.com/acme/rules"
	selfHostedGitLab = "https://gitlab.example.test:8443/acme/platform/rules"
)

func ids(result search.Result) []string {
	out := []string{}
	for _, hit := range result.Hits {
		out = append(out, fmt.Sprintf("%s %s live=%t known=%t", hit.Kind, hit.ID, hit.Live, hit.Known))
	}
	return out
}

func repoOf(raw, provider string) *git.RepoURL {
	repo, err := git.ParseRepoURL(raw, provider)
	if err != nil {
		panic(err)
	}
	return &repo
}

var _ = DescribeTable("Classify",
	func(text string, want []search.Ref) {
		Expect(search.Classify(text)).To(Equal(want))
	},
	Entry("an issue key in any case", " acme-12 ", []search.Ref{{Kind: search.RefIssueKey, Value: "ACME-12"}}),
	Entry("an encoding that matches the key grammar is free text", "UTF-8", []search.Ref(nil)),
	Entry("a short SHA", "ABCDEF1", []search.Ref{{Kind: search.RefSHA, Value: "abcdef1"}}),
	Entry("a six-character hex word is free text", "abcdef", []search.Ref(nil)),
	Entry("#12", "#12", []search.Ref{{Kind: search.RefPullRequest, Value: "12", Number: 12}}),
	Entry("PR 12", "pr 12", []search.Ref{{Kind: search.RefPullRequest, Value: "12", Number: 12}}),
	Entry("!12", "!12", []search.Ref{{Kind: search.RefPullRequest, Value: "12", Number: 12}}),
	Entry("an overflowing # number", "#9223372036854775808", []search.Ref(nil)),
	Entry("an overflowing ! number", "!9223372036854775808", []search.Ref(nil)),
	Entry("an overflowing PR number", "PR 9223372036854775808", []search.Ref(nil)),
	Entry("a GitHub pull request URL", repoURL+"/pull/7", []search.Ref{{Kind: search.RefPullRequestURL, Value: "7", Number: 7, Repo: repoOf(repoURL, "")}}),
	Entry("a GitHub pull request URL with UI parameters", repoURL+"/pull/7?diff=split#discussion_r1", []search.Ref{{Kind: search.RefPullRequestURL, Value: "7", Number: 7, Repo: repoOf(repoURL, "")}}),
	Entry("a self-hosted GitLab merge request URL", selfHostedGitLab+"/-/merge_requests/7?tab=changes#note_1", []search.Ref{{Kind: search.RefPullRequestURL, Value: "7", Number: 7, Repo: repoOf(selfHostedGitLab, models.ConnectionTypeGitlab)}}),
	Entry("a pull request URL on an unknown host", "https://git.example.test/acme/rules/pull/7", []search.Ref(nil)),
	Entry("a GitHub commit URL", repoURL+"/commit/ABCDEF1234", []search.Ref{{Kind: search.RefCommitURL, Value: "abcdef1234", Repo: repoOf(repoURL, "")}}),
	Entry("free text", "rounding fix", []search.Ref(nil)),
)

var _ = It("ranks known issues by what they say, after a key and before a title, and says what is lacking", func() {
	source := search.IssueSource{
		Known: func(context.Context) ([]search.Hit, error) {
			return []search.Hit{{ID: "TAX-1", Title: "Levy"}, {ID: "ACME-2", Title: "Syntax"}, {ID: "ACME-3", Title: "VAT"}, {ID: "ACME-4", Title: "Tax rate"}}, nil
		},
		Text: func(context.Context, search.Query) ([]search.Hit, error) {
			return []search.Hit{{ID: "ACME-4", Title: "Tax rate"}, {ID: "ACME-3", Title: "VAT"}}, &search.Degraded{Err: errors.New("no plugin")}
		},
	}
	result := search.Search(context.Background(), []search.Source{source}, search.Options{Text: "tax"})
	Expect(ids(result)).To(Equal([]string{"issue TAX-1 live=false known=true", "issue ACME-4 live=false known=true", "issue ACME-3 live=false known=true", "issue ACME-2 live=false known=true"}))
	Expect(result.Sources).To(Equal([]search.SourceResult{{Name: "jira", Kind: search.KindIssue, Hits: 4, Warning: "no plugin"}}))
})

var _ = Describe("Search", func() {
	var (
		ctx    = context.Background()
		lookup map[string]int
		issues search.IssueSource
	)
	BeforeEach(func() {
		lookup = map[string]int{}
		issues = search.IssueSource{
			Known: func(context.Context) ([]search.Hit, error) {
				return []search.Hit{{ID: "ACME-101", Title: "Tolerance shortfall"}, {ID: "ACME-102", Title: "Overlay rounding"}, {ID: "ACME-103", Title: "Late payment"}}, nil
			},
			Lookup: func(_ context.Context, key string) (search.Hit, error) {
				lookup[key]++
				if key == "ACME-404" {
					return search.Hit{}, errors.New("jira 404 for ACME-404")
				}
				return search.Hit{Title: "Live " + key, URL: "https://jira.example/browse/" + key}, nil
			},
		}
	})

	Describe("issues", func() {
		It("matches known issues by key prefix and title without a live lookup for free text", func() {
			result := search.Search(ctx, []search.Source{issues}, search.Options{Text: "acme-"})
			Expect(ids(result)).To(Equal([]string{"issue ACME-101 live=false known=true", "issue ACME-102 live=false known=true", "issue ACME-103 live=false known=true"}))
			Expect(ids(search.Search(ctx, []search.Source{issues}, search.Options{Text: "ROUNDING"}))).To(Equal([]string{"issue ACME-102 live=false known=true"}))
			Expect(lookup).To(BeEmpty())
		})

		It("reads a typed key live, first and once, keeping Known for a key the host knows", func() {
			result := search.Search(ctx, []search.Source{issues}, search.Options{Text: "acme-102"})
			Expect(result.Hits).To(Equal([]search.Hit{{Kind: search.KindIssue, Source: "jira", ID: "ACME-102", Title: "Live ACME-102", URL: "https://jira.example/browse/ACME-102", Known: true, Live: true}}))
			Expect(lookup).To(Equal(map[string]int{"ACME-102": 1}))
		})

		It("finds a key nobody knows, and keeps a failed read as a hit with its error", func() {
			Expect(ids(search.Search(ctx, []search.Source{issues}, search.Options{Text: "ACME-999"}))).To(Equal([]string{"issue ACME-999 live=true known=false"}))
			Expect(search.Search(ctx, []search.Source{issues}, search.Options{Text: "ACME-404"}).Hits).To(Equal([]search.Hit{{Kind: search.KindIssue, Source: "jira", ID: "ACME-404", Live: true, Error: "jira 404 for ACME-404"}}))
		})
	})

	Describe("pull requests", func() {
		updated := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
		pulls := []git.PullRequest{
			{Number: 7, URL: repoURL + "/pull/7", State: git.PullRequestOpen, Title: "ACME-102 fix overlay rounding", Head: "fix/rounding", Base: "main", Author: "dev", UpdatedAt: updated},
			{Number: 8, URL: repoURL + "/pull/8", State: git.PullRequestOpen, Title: "Bump rules", Head: "bump", Base: "main"},
		}
		sourceFor := func(raw, providerType string, provider git.Provider) search.PullRequestSource {
			repo, err := git.NewRepository(git.RepositoryOptions{URL: raw, Provider: provider, ProviderType: providerType})
			Expect(err).NotTo(HaveOccurred())
			return search.PullRequestSource{Repository: search.Repository{Repository: repo}}
		}
		source := func(provider git.Provider) search.PullRequestSource {
			s := sourceFor(repoURL, models.ConnectionTypeGithub, provider)
			s.Labels = map[string]string{"connection": "github"}
			return s
		}

		It("reads #7 live with its state, branches and URL", func() {
			result := search.Search(ctx, []search.Source{source(fakeProvider{pulls: pulls})}, search.Options{Text: "#7"})
			Expect(result.Hits).To(Equal([]search.Hit{{
				Kind: search.KindPullRequest, Source: "github.com/acme/rules", ID: "#7", Number: 7, Title: "ACME-102 fix overlay rounding", Status: "open", StatusCategory: "in_progress",
				Author: "dev", Date: &updated, URL: repoURL + "/pull/7", Base: "main", Head: "fix/rounding", Repository: "acme/rules", Live: true,
				Labels: map[string]string{"connection": "github"},
			}}))
		})

		It("matches an issue key in open pull request titles beside the issue lookup", func() {
			result := search.Search(ctx, []search.Source{issues, source(fakeProvider{pulls: pulls})}, search.Options{Text: "ACME-102"})
			Expect(ids(result)).To(Equal([]string{"issue ACME-102 live=true known=true", "pull-request #7 live=false known=false"}))
		})

		It("ignores a pull request URL of another repository", func() {
			Expect(search.Search(ctx, []search.Source{source(fakeProvider{pulls: pulls})}, search.Options{Text: "https://github.com/other/repo/pull/7"}).Hits).To(BeEmpty())
		})

		DescribeTable("looks up pull request URLs through the configured repository", func(clone, provider, raw string) {
			s := sourceFor(clone, provider, fakeProvider{pulls: pulls, listErr: errors.New("unexpected title search")})
			result := search.Search(ctx, []search.Source{s}, search.Options{Text: raw})
			Expect(ids(result)).To(Equal([]string{"pull-request #7 live=true known=false"}))
		},
			Entry("a self-hosted GitLab subgroup and web port", selfHostedGitLab+".git", models.ConnectionTypeGitlab, selfHostedGitLab+"/-/merge_requests/7?tab=changes#note_1"),
			Entry("GitHub over SSH with a port", "ssh://git@github.com:2222/acme/rules.git", models.ConnectionTypeGithub, repoURL+"/pull/7?diff=split#discussion_r1"),
			Entry("Azure over SSH", "git@ssh.dev.azure.com:v3/acme/Platform/rules", models.ConnectionTypeAzureDevops, "https://dev.azure.com/acme/Platform/_git/rules/pullrequest/7"),
			Entry("legacy Azure over SSH", "ssh://git@vs-ssh.visualstudio.com:2222/v3/acme/Platform/rules", models.ConnectionTypeAzureDevops, "https://acme.visualstudio.com/DefaultCollection/Platform/_git/rules/pullrequest/7"),
		)

		DescribeTable("ignores a recognized pull request URL for a different repository or provider", func(clone, provider, raw string) {
			s := sourceFor(clone, provider, fakeProvider{pulls: pulls, listErr: errors.New("unexpected title search")})
			result := search.Search(ctx, []search.Source{s}, search.Options{Text: raw})
			Expect(result).To(Equal(search.Result{Hits: []search.Hit{}, Sources: []search.SourceResult{{Name: s.Name(), Kind: search.KindPullRequest}}}))
		},
			Entry("a different web port", selfHostedGitLab, models.ConnectionTypeGitlab, "https://gitlab.example.test:9443/acme/platform/rules/-/merge_requests/7"),
			Entry("an Azure URL with a different web port", "https://dev.azure.com:8443/acme/Platform/_git/rules", models.ConnectionTypeAzureDevops, "https://dev.azure.com/acme/Platform/_git/rules/pullrequest/7"),
			Entry("a different host", selfHostedGitLab, models.ConnectionTypeGitlab, "https://other.example.test:8443/acme/platform/rules/-/merge_requests/7"),
			Entry("a GitLab URL for a GitHub repository", "https://git.example.test/acme/rules", models.ConnectionTypeGithub, "https://git.example.test/acme/rules/-/merge_requests/7"),
		)

		It("keeps same-numbered pull requests on different hosts and counts their hits independently", func() {
			sources := []search.Source{
				sourceFor("git@github.com:acme/rules.git", models.ConnectionTypeGithub, fakeProvider{pulls: pulls}),
				sourceFor("https://gitlab.com/acme/rules", models.ConnectionTypeGitlab, fakeProvider{pulls: pulls}),
			}
			result := search.Search(ctx, sources, search.Options{Text: "#7"})
			Expect(result.Sources).To(Equal([]search.SourceResult{
				{Name: "github.com/acme/rules", Kind: search.KindPullRequest, Hits: 1},
				{Name: "gitlab.com/acme/rules", Kind: search.KindPullRequest, Hits: 1},
			}))
			Expect(result.Hits).To(ConsistOf(HaveField("Source", "github.com/acme/rules"), HaveField("Source", "gitlab.com/acme/rules")))
			result = search.Search(ctx, sources, search.Options{Text: "#7", Limit: 1})
			Expect(result.Sources[1].Hits).To(BeZero())
		})

		It("skips a provider without pull requests and records a listing failure on the source", func() {
			result := search.Search(ctx, []search.Source{source(fakeProvider{unsupported: true})}, search.Options{Text: "bump"})
			Expect(result.Sources).To(Equal([]search.SourceResult{{Name: "github.com/acme/rules", Kind: search.KindPullRequest, Skipped: "pull requests: not supported by this provider"}}))
			result = search.Search(ctx, []search.Source{issues, source(fakeProvider{listErr: errors.New("github 502")})}, search.Options{Text: "rounding"})
			Expect([]any{ids(result), result.Sources[1].Error}).To(Equal([]any{[]string{"issue ACME-102 live=false known=true"}, "github 502"}))
		})
	})

	Describe("commits", func() {
		var (
			fixture commitFixture
			commits search.CommitSource
		)
		BeforeEach(func() {
			fixture = newCommitFixture("init", "ACME-102 fix overlay rounding", "bump rules")
			repo, err := git.NewRepository(git.RepositoryOptions{URL: fixture.URL})
			Expect(err).NotTo(HaveOccurred())
			commits = search.CommitSource{Repository: search.Repository{Name: "rules", Repository: repo, Cache: &git.Cache{Root: GinkgoT().TempDir()}, Ref: "main"}}
		})

		It("matches subjects in the branch history", func(ctx SpecContext) {
			result := search.Search(ctx, []search.Source{commits}, search.Options{Text: "rounding"})
			sha := fixture.SHAs["ACME-102 fix overlay rounding"]
			Expect([]any{ids(result), result.Hits[0].SHA, result.Hits[0].Author}).To(Equal([]any{[]string{"commit " + sha[:7] + " live=false known=false"}, sha, "Fixture"}))
		})

		It("finds a commit by a short SHA prefix", func(ctx SpecContext) {
			sha := fixture.SHAs["bump rules"]
			result := search.Search(ctx, []search.Source{commits}, search.Options{Text: sha[:9]})
			Expect([]any{ids(result), result.Hits[0].Title}).To(Equal([]any{[]string{"commit " + sha[:7] + " live=true known=false"}, "bump rules"}))
		})
	})

	It("skips a kind the caller may not see and a kind not requested, still searching the rest", func() {
		refused := errors.New("needs xml:diff")
		failed := search.Failed("rules", search.KindCommit, errors.New("no release repository"))
		result := search.Search(ctx, []search.Source{issues, failed}, search.Options{
			Text: "rounding", Kinds: []search.Kind{search.KindIssue, search.KindCommit},
			Authorize: func(_ context.Context, kind search.Kind) error {
				if kind == search.KindCommit {
					return refused
				}
				return nil
			},
		})
		Expect(result.Sources).To(Equal([]search.SourceResult{
			{Name: "jira", Kind: search.KindIssue, Hits: 1},
			{Name: "rules", Kind: search.KindCommit, Skipped: "not authorized: needs xml:diff"},
		}))
		result = search.Search(ctx, []search.Source{issues, failed}, search.Options{Text: "rounding"})
		Expect(result.Sources[1]).To(Equal(search.SourceResult{Name: "rules", Kind: search.KindCommit, Error: "no release repository"}))
	})

	It("caps each kind at the limit", func() {
		Expect(search.Search(ctx, []search.Source{issues}, search.Options{Text: "acme", Limit: 2}).Hits).To(HaveLen(2))
	})

	It("deduplicates full commit SHAs and keeps distinct commits sharing a display ID", func() {
		const firstSHA = "abcdef1000000000000000000000000000000000"
		const secondSHA = "abcdef1111111111111111111111111111111111"
		first := search.Hit{ID: "abcdef1", SHA: firstSHA, Live: true}
		second := search.Hit{ID: "abcdef1", SHA: secondSHA}
		duplicate := search.Hit{ID: "abcdef100", SHA: firstSHA}
		result := search.Search(ctx, []search.Source{
			commitHits{name: "primary", hits: []search.Hit{duplicate, second, first}},
			commitHits{name: "mirror", hits: []search.Hit{first}},
		}, search.Options{Text: "abcdef1"})
		first.Kind, first.Source = search.KindCommit, "primary"
		second.Kind, second.Source = search.KindCommit, "primary"
		mirror := first
		mirror.Source = "mirror"
		Expect(result.Hits).To(Equal([]search.Hit{first, mirror, second}))
	})
})
