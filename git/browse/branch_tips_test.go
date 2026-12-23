package browse_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/browse"
	"github.com/flanksource/commons-db/models"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type tipProvider struct {
	git.Provider
	tips []git.BranchTip
	err  error
}

func (p tipProvider) BranchTips(context.Context, git.RepoURL) ([]git.BranchTip, error) {
	return p.tips, p.err
}

var _ = Describe("Branch tips in a ref listing", func() {
	date := time.Date(2026, 12, 2, 9, 30, 0, 0, time.UTC)
	refs := func(ctx context.Context, provide func(sha string) tipProvider) (browse.Refs, string, error) {
		dir := GinkgoT().TempDir()
		gitAt(dir, "init", "-b", "main")
		Expect(os.WriteFile(filepath.Join(dir, "rules.xml"), []byte("<Rules/>"), 0o644)).To(Succeed())
		gitAt(dir, "add", "rules.xml")
		gitAt(dir, "commit", "-m", "add rules")
		sha := gitAt(dir, "rev-parse", "HEAD")
		connection := models.Connection{Name: "rules", Type: models.ConnectionTypeGit, URL: "file://" + dir}
		service, err := browse.New(browse.Options{Cache: &git.Cache{Root: GinkgoT().TempDir()},
			Client: func(ctx context.Context, _ string) (*git.Client, models.Connection, error) {
				client, err := git.FromConnection(dbcontext.NewContext(ctx), connection)
				if err == nil {
					provider := provide(sha)
					provider.Provider = client.Provider
					client.Provider = provider
				}
				return client, connection, err
			}})
		Expect(err).NotTo(HaveOccurred())
		listed, err := service.Refs(ctx, browse.Request{Connection: "rules"})
		return listed, sha, err
	}

	It("dates each branch and describes the commit it lists", func(ctx SpecContext) {
		listed, sha, err := refs(ctx, func(sha string) tipProvider {
			return tipProvider{tips: []git.BranchTip{{Name: "main", SHA: sha, Author: "Ada", Subject: "add rules", Date: date}}}
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(listed.Branches).To(Equal([]browse.Ref{{Name: "main", SHA: sha, Author: "Ada", Subject: "add rules", Date: date}}))
	})

	It("keeps another commit's author and subject off a branch that just moved", func(ctx SpecContext) {
		listed, sha, err := refs(ctx, func(string) tipProvider {
			return tipProvider{tips: []git.BranchTip{{Name: "main", SHA: "previous", Author: "Ada", Subject: "older", Date: date}}}
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(listed.Branches).To(Equal([]browse.Ref{{Name: "main", SHA: sha, Date: date}}))
	})

	It("fails when the provider cannot describe the tips", func(ctx SpecContext) {
		_, _, err := refs(ctx, func(string) tipProvider { return tipProvider{err: errors.New("upstream down")} })
		Expect(err).To(MatchError(And(ContainSubstring("read the branch tips"), ContainSubstring("upstream down"))))
	})
})
