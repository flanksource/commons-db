package workspace

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	dbcontext "github.com/flanksource/commons-db/context"
)

var _ = Describe("Diff since a snapshot", func() {
	var (
		ctx  dbcontext.Context
		repo string
		ws   *Workspace
		snap *Snapshot
	)

	BeforeEach(func() {
		ctx = dbcontext.New()
		repo = initRepo()
		write(repo, "edited.txt", "one\ntwo\nthree\n")
		write(repo, "moved.txt", "a\nb\nc\nd\ne\nf\n")
		write(repo, "logo.bin", "\x00\x01\x02")
		git(repo, "add", "-A")
		git(repo, "commit", "-m", "files")
		write(repo, "edited.txt", "ONE\ntwo\nthree\n")

		var err error
		ws, err = Prepare(ctx, Options{Source: repo, Kind: KindHead})
		Expect(err).ToNot(HaveOccurred())
		snap, err = ws.Snapshot(ctx, "run/1")
		Expect(err).ToNot(HaveOccurred())
	})

	It("counts lines of edited, renamed, untracked and binary files", func() {
		write(repo, "edited.txt", "ONE\ntwo\nTHREE\nfour\n")
		git(repo, "mv", "moved.txt", "renamed.txt")
		write(repo, "logo.bin", "\x00\x03")
		write(repo, "new.txt", "x\ny\n")

		diff, err := ws.Diff(ctx, DiffOptions{From: snap.Commit, Stat: true})
		Expect(err).ToNot(HaveOccurred())
		Expect(diff.Changes).To(ConsistOf(
			// The edit made before the snapshot (ONE) is not counted.
			Change{Status: StatusModified, Path: "edited.txt", Additions: 2, Deletions: 1},
			Change{Status: StatusModified, Path: "logo.bin", Binary: true},
			Change{Status: StatusAdded, Path: "new.txt", Additions: 2},
			Change{Status: StatusRenamed, Path: "renamed.txt", From: "moved.txt"},
		))
	})

	It("limits a diff to literal paths", func() {
		write(repo, "a[1].txt", "bracket\n")
		write(repo, "a1.txt", "plain\n")
		diff, err := ws.Diff(ctx, DiffOptions{From: snap.Commit, Patch: true, Stat: true, Paths: []string{"a[1].txt"}})
		Expect(err).ToNot(HaveOccurred())
		Expect(diff.Changes).To(Equal([]Change{{Status: StatusAdded, Path: "a[1].txt", Additions: 1}}))
		Expect(string(diff.Patch)).To(And(ContainSubstring("+bracket"), Not(ContainSubstring("plain"))))
	})

	It("drops a snapshot, once or twice", func() {
		Expect(git(repo, "for-each-ref", "refs/snapshots")).ToNot(BeEmpty())
		Expect(ws.DropSnapshot(ctx, "run/1")).To(Succeed())
		Expect(git(repo, "for-each-ref", "refs/snapshots")).To(BeEmpty())
		Expect(ws.DropSnapshot(ctx, "run/1")).To(Succeed())
	})
})
