package git_test

import (
	"errors"
	"path/filepath"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("picking a branch's net diff as one commit", func() {
	var (
		upstream, country     bareRepo
		cache                 *git.Cache
		repo, source          *git.Repository
		mergeBase, countryTip string
	)
	BeforeEach(func() {
		upstream = newBareRepo("rules")
		country = newFork(upstream)
		cache = &git.Cache{Root: GinkgoT().TempDir()}
		repo, source = newRepository(country.FileURL(), git.Auth{}), newRepository(upstream.FileURL(), git.Auth{})
		countryTip = country.commitOn(fixtureCommit{Branch: "main", Path: "country.xml", Content: "<BW/>\n", Message: "country"})
		// The branch edits a rule twice, with a merge of main between the edits.
		upstream.commitOn(fixtureCommit{Branch: "change", From: upstream.Main, Path: "rule.xml", Content: "<Draft/>\n", Message: "draft"})
		mergeBase = upstream.commitOn(fixtureCommit{Branch: "main", Path: "unported.xml", Content: "<Unported/>\n", Message: "unported"})
		upstream.mergeInto("change", "main")
	})
	finish := func() string {
		return upstream.commitOn(fixtureCommit{Branch: "change", Path: "rule.xml", Content: "<Final/>\n", Message: "final"})
	}
	diff := func(head string) *git.PickDiff {
		return &git.PickDiff{Base: mergeBase, Head: head, Message: "PR #42: Edit the rule"}
	}
	port := func(head string) git.ChangeRequest {
		return git.ChangeRequest{Base: "main", BaseSHA: countryTip, Branch: "onto/one", Author: fixtureSignature, Source: source, PickDiff: diff(head)}
	}
	preview := func(head string) git.CherryPickPreviewOptions {
		return git.CherryPickPreviewOptions{Base: "main", Source: source, PickDiff: diff(head)}
	}

	It("lands only the branch's own change, as one commit, on another repository", func(ctx SpecContext) {
		head := finish()

		skipped, err := cache.PreviewCherryPick(ctx, repo, preview(head))
		Expect(err).NotTo(HaveOccurred())
		Expect(skipped).To(BeEmpty())
		result, err := cache.Apply(ctx, repo, port(head))

		Expect(err).NotTo(HaveOccurred())
		Expect(gitFixture(country.Path, "log", "--format=%B", countryTip+".."+result.CommitSHA)).To(Equal("PR #42: Edit the rule"))
		Expect(gitFixture(country.Path, "diff", "--name-status", countryTip, result.CommitSHA)).To(Equal("A\trule.xml"))
		Expect(gitFixture(country.Path, "show", result.CommitSHA+":rule.xml")).To(Equal("<Final/>"))
	})

	It("names the head and the conflicting files, pushing nothing", func(ctx SpecContext) {
		countryTip = country.commitOn(fixtureCommit{Branch: "main", Path: "rule.xml", Content: "<Country/>\n", Message: "country rule"})
		head := finish()

		_, previewErr := cache.PreviewCherryPick(ctx, repo, preview(head))
		_, applyErr := cache.Apply(ctx, repo, port(head))

		for _, err := range []error{previewErr, applyErr} {
			conflict, ok := errors.AsType[*git.CherryPickConflictError](err)
			Expect(ok).To(BeTrue(), "%v", err)
			Expect(*conflict).To(Equal(git.CherryPickConflictError{Commit: head, Files: []string{"rule.xml"}}))
		}
		Expect(gitFixture(country.Path, "branch", "--list", "onto/one")).To(BeEmpty())
	})

	It("reports a change the base already has", func(ctx SpecContext) {
		countryTip = country.commitOn(fixtureCommit{Branch: "main", Path: "rule.xml", Content: "<Final/>\n", Message: "by hand"})
		head := finish()

		skipped, err := cache.PreviewCherryPick(ctx, repo, preview(head))
		Expect(err).NotTo(HaveOccurred())
		Expect(skipped).To(Equal([]string{head}))

		_, err = cache.Apply(ctx, repo, port(head))
		empty, ok := errors.AsType[*git.CherryPickEmptyError](err)
		Expect(ok).To(BeTrue(), "%v", err)
		Expect(*empty).To(Equal(git.CherryPickEmptyError{Commit: head, Base: "main"}))

		request := port(head)
		request.AllowEmpty = true
		_, err = cache.Apply(ctx, repo, request)
		Expect(err).To(MatchError("change onto/one has nothing to push: every cherry-pick was already on main"))
		Expect(gitFixture(country.Path, "branch", "--list", "onto/one")).To(BeEmpty())
	})

	It("leaves the mirrors' objects alone when previewing", func(ctx SpecContext) {
		head := finish()
		objects := func() (counts []string) {
			for _, r := range []*git.Repository{repo, source} {
				counts = append(counts, gitFixture(filepath.Join(cache.Root, "v2", r.URL.CacheKey(), "mirror.git"), "count-objects", "-v"))
			}
			return counts
		}
		_, err := cache.Log(ctx, repo, git.LogOptions{Base: "main", Head: head, HeadFrom: source})
		Expect(err).NotTo(HaveOccurred())
		before := objects()

		_, err = cache.PreviewCherryPick(ctx, repo, preview(head))

		Expect(err).NotTo(HaveOccurred())
		Expect(objects()).To(Equal(before))
	})

	It("refuses a diff beside other content, one without a message and short SHAs", func(ctx SpecContext) {
		head := finish()
		beside, short, untitled, both := port(head), port(head), port(head), preview(head)
		beside.CherryPick, both.CherryPick = []string{head}, []string{head}
		short.PickDiff.Base, untitled.PickDiff.Message = "abc", " "

		_, err := cache.Apply(ctx, repo, beside)
		Expect(err).To(MatchError(ContainSubstring("takes no other content")))
		_, err = cache.Apply(ctx, repo, short)
		Expect(err).To(MatchError(ContainSubstring("full 40-character")))
		_, err = cache.Apply(ctx, repo, untitled)
		Expect(err).To(MatchError(ContainSubstring("needs a message")))
		_, err = cache.PreviewCherryPick(ctx, repo, both)
		Expect(err).To(MatchError(ContainSubstring("commits or a diff, not both")))
	})
})
