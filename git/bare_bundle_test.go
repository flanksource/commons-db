// Tests that a Bare writes a ref as a git bundle, and reads a bundle of one branch back under a ref
// of its own that the caller drops.
package git_test

import (
	"bytes"
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Bare bundles", func() {
	var fixture bareRepo
	var bare *git.Bare
	BeforeEach(func() {
		fixture = newBareRepo("bundled")
		bare = &git.Bare{Dir: fixture.Path}
	})

	It("writes a ref and its history as a bundle another repository can clone", func(ctx SpecContext) {
		var bundle bytes.Buffer
		Expect(bare.WriteBundle(ctx, "feature", &bundle)).To(Succeed())
		file := filepath.Join(fixtureTempDir(), "feature.bundle")
		Expect(os.WriteFile(file, bundle.Bytes(), 0o644)).To(Succeed())
		clone := filepath.Join(fixtureTempDir(), "clone")
		gitFixture(filepath.Dir(clone), "clone", "-q", "--bare", file, clone)
		Expect(gitFixture(clone, "rev-parse", "refs/heads/feature")).To(Equal(fixture.Feature))
	})

	It("reads the one branch a bundle holds under a ref of its own, which the caller drops", func(ctx SpecContext) {
		other := newBareRepo("other")
		var bundle bytes.Buffer
		Expect((&git.Bare{Dir: other.Path}).WriteBundle(ctx, "feature", &bundle)).To(Succeed())

		head, drop, err := bare.FetchBundle(ctx, &bundle)
		Expect(err).NotTo(HaveOccurred())
		Expect(head.Name).To(Equal("feature"))
		Expect(head.SHA).To(Equal(other.Feature))
		Expect(head.FullName).To(HavePrefix("refs/commons-bundle/"))
		Expect(bare.Resolve(ctx, head.FullName)).To(Equal(other.Feature))

		Expect(drop()).To(Succeed())
		_, err = bare.Resolve(ctx, head.FullName)
		Expect(err).To(MatchError(git.ErrRevisionNotFound))
		Expect(gitFixture(fixture.Path, "cat-file", "-t", other.Feature)).To(Equal("commit"), "the commits stay; only the ref goes")
	})

	It("reads a bundle of HEAD, as a run's commits come back", func(ctx SpecContext) {
		other := newBareRepo("detached")
		file := filepath.Join(fixtureTempDir(), "head.bundle")
		gitFixture(other.Path, "bundle", "create", file, "HEAD")
		bundle, err := os.Open(file)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(bundle.Close)

		head, drop, err := bare.FetchBundle(ctx, bundle)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(drop)
		Expect(head.Name).To(Equal("HEAD"))
		Expect(head.SHA).To(Equal(other.Main))
		Expect(bare.Resolve(ctx, head.FullName)).To(Equal(other.Main))
	})

	It("refuses a bundle of more than one branch", func(ctx SpecContext) {
		file := filepath.Join(fixtureTempDir(), "two.bundle")
		gitFixture(fixture.Path, "bundle", "create", file, "main", "feature")
		bundle, err := os.Open(file)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(bundle.Close)

		_, _, err = bare.FetchBundle(ctx, bundle)
		Expect(err).To(MatchError(ContainSubstring("the bundle has 2 branches; it must have one")))
		Expect(gitFixture(fixture.Path, "for-each-ref", "refs/commons-bundle/")).To(BeEmpty())
	})
})
