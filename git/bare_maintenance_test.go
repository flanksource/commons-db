package git_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Bare repository maintenance", func() {
	var fixture bareRepo
	var bare *git.Bare
	BeforeEach(func() {
		fixture = newBareRepo("maintenance")
		bare = &git.Bare{Dir: fixture.Path}
	})

	It("lists raw ref tips under the requested namespace", func(ctx SpecContext) {
		Expect(bare.Refs(ctx, git.BareRefsOptions{Prefixes: []string{"refs/tags/"}})).To(Equal([]git.BareRef{
			{Name: "refs/tags/v1", SHA: fixture.TagObj},
			{Name: "refs/tags/v1-lite", SHA: fixture.First},
		}))
	})

	It("deletes refs atomically only if their tips still match", func(ctx SpecContext) {
		refs := []git.BareRef{
			{Name: "refs/cache/first", SHA: fixture.First},
			{Name: "refs/cache/second", SHA: fixture.Main},
		}
		for _, ref := range refs {
			Expect(bare.UpdateRef(ctx, ref.Name, ref.SHA)).To(Succeed())
		}
		options := git.BareRefsOptions{Prefixes: []string{"refs/cache/"}}
		stale := []git.BareRef{refs[0], {Name: refs[1].Name, SHA: fixture.First}}
		Expect(bare.DeleteRefs(ctx, stale)).NotTo(Succeed())
		Expect(bare.Refs(ctx, options)).To(Equal(refs))
		Expect(bare.DeleteRefs(ctx, refs)).To(Succeed())
		Expect(bare.Refs(ctx, options)).To(BeEmpty())
	})

	It("counts history shared by multiple tips only once", func(ctx SpecContext) {
		size, err := bare.ReachableObjectBytes(ctx, []string{fixture.Feature})
		Expect(err).NotTo(HaveOccurred())
		Expect(size).To(BeNumerically(">", 0))
		Expect(bare.ReachableObjectBytes(ctx, []string{fixture.First, fixture.Feature, fixture.Feature})).To(Equal(size))
		_, err = bare.ReachableObjectBytes(ctx, []string{"--all"})
		Expect(err).To(MatchError(ContainSubstring("object ID")))
	})

	It("keeps fresh objects until the requested prune cutoff", func(ctx SpecContext) {
		path := filepath.Join(GinkgoT().TempDir(), "unreachable.txt")
		Expect(os.WriteFile(path, []byte("a loose object without a ref"), 0o600)).To(Succeed())
		sha := gitFixture(fixture.Path, "hash-object", "-w", path)
		size, err := bare.ObjectBytes(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(size).To(BeNumerically(">", 0))
		Expect(bare.GC(ctx, git.GCOptions{PruneBefore: time.Now().Add(-time.Hour)})).To(Succeed())
		Expect(gitFixture(fixture.Path, "cat-file", "-t", sha)).To(Equal("blob"))
		Expect(bare.GC(ctx, git.GCOptions{PruneBefore: time.Now().Add(time.Hour)})).To(Succeed())
		cmd := exec.CommandContext(ctx, "git", "-C", fixture.Path, "cat-file", "-e", sha)
		Expect(cmd.Run()).NotTo(Succeed())
		Expect(bare.Resolve(ctx, "main")).To(Equal(fixture.Main))
	})
})
