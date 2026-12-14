package fsstore_test

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/fs"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/fsstore"
)

var _ = Describe("a store over a hierarchical filesystem", func() {
	storeBehaviour(func() (chunklog.Store, string) {
		return fsstore.New(fs.NewLocalFS(GinkgoT().TempDir())), ""
	}, noFencing)

	It("refuses a key that could escape the filesystem root", func(ctx SpecContext) {
		store := fsstore.New(fs.NewLocalFS(GinkgoT().TempDir()))
		for _, key := range []string{"", "/abs/key", "logs/../../escape"} {
			Expect(store.Put(ctx, key, strings.NewReader("x"))).To(MatchError(ContainSubstring("invalid key")), key)
		}
	})
})

var _ = Describe("the local-disk store", func() {
	storeBehaviour(func() (chunklog.Store, string) {
		store, err := chunklog.NewDirStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		return store, ""
	}, atomicFencing)
})
