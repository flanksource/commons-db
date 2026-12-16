package comments_test

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/comments"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestStream(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Git comments") }

var _ = Describe("comment stream", func() {
	var opt comments.Options
	var store *comments.Store
	var root comments.Comment
	var event comments.Event
	var dir string
	cmd := func(args ...string) string {
		c := exec.Command("git", args...)
		c.Dir = dir
		out, err := c.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(out))
		return string(out)
	}
	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		cmd("init", "--bare", "--quiet")
		repo, err := git.NewRepository(git.RepositoryOptions{URL: "file://" + dir})
		Expect(err).NotTo(HaveOccurred())
		opt = comments.Options{Cache: &git.Cache{Root: GinkgoT().TempDir()}, Repository: repo, Branch: "review/comments"}
		store, err = comments.New(opt)
		Expect(err).NotTo(HaveOccurred())
		root = comments.Comment{ID: "thread", TenantID: "tenant", Target: comments.Target{ScopeURI: "oipa://example", URI: "oipa://example/requirements/1", Kind: "requirement"}, Version: 1, Status: "open", Phase: comments.Active, CreatedAt: time.Now().UTC()}
		event = comments.Event{CommentID: root.ID, Kind: "created", At: root.CreatedAt}
	})
	It("publishes one orphan commit, deduplicates and reads from a fresh cache", func(ctx SpecContext) {
		_, err := store.Create(ctx, root, "request", "hash", event)
		Expect(err).NotTo(HaveOccurred())
		opt.Cache = &git.Cache{Root: GinkgoT().TempDir()}
		other, err := comments.New(opt)
		Expect(err).NotTo(HaveOccurred())
		Expect(other.Create(ctx, root, "request", "hash", event)).To(Equal(root))
		_, err = other.Create(ctx, root, "request", "different", event)
		Expect(errors.Is(err, comments.ErrConflict)).To(BeTrue())
		Expect(cmd("rev-list", "--count", opt.Branch)).To(Equal("1\n"))
		event.Sequence = 1
		Expect(other.Events(ctx, "tenant", root.Target.ScopeURI, 0, 10)).To(Equal([]comments.Event{event}))
	})
	It("publishes dependent changes together, pages unread threads and rejects stale writes", func(ctx SpecContext) {
		p := comments.Principal{TenantID: "tenant", Actor: comments.Actor{Kind: "user", ID: "reader"}}
		filter := comments.Filter{ScopeURI: root.Target.ScopeURI, Limit: 10, Unread: true, Kind: []string{"page"}, Status: []string{"-resolved"}}
		reply := func(current comments.Comment) (comments.Change, error) {
			current.Version++
			return comments.Change{Comment: current, Message: &comments.Message{ID: "reply", Body: "answer"}, Event: comments.Event{CommentID: root.ID, Kind: "reply"}}, nil
		}
		Expect(store.Transaction(ctx, func(tx *comments.Store) error {
			if _, err := tx.Create(ctx, root, "request", "hash", event); err != nil {
				return err
			}
			_, err := tx.Mutate(ctx, "tenant", root.ID, 1, reply)
			return err
		})).To(Succeed())
		Expect(cmd("rev-list", "--count", opt.Branch)).To(Equal("1\n"))
		m := comments.ReadMarker{CommentID: root.ID, Version: 2, At: root.CreatedAt}
		Expect(store.MarkRead(ctx, p, m)).To(Equal(m))
		page, err := store.Page(ctx, p, filter)
		Expect(err).NotTo(HaveOccurred())
		Expect(page.Items).To(BeEmpty())
		p.Actor.ID = "other"
		page, err = store.Page(ctx, p, filter)
		Expect(err).NotTo(HaveOccurred())
		Expect(page.Items).To(HaveLen(1))
		Expect(page.Items[0].Messages).To(Equal([]comments.Message{{ID: "reply", Body: "answer"}}))
		_, err = store.Mutate(ctx, "tenant", root.ID, 1, reply)
		Expect(err).To(MatchError(comments.ErrConflict))
		Expect(cmd("rev-list", "--count", opt.Branch)).To(Equal("2\n"))
	})
	It("rebases disjoint concurrent writes and numbers events at publication", func(ctx SpecContext) {
		other, err := comments.New(opt)
		Expect(err).NotTo(HaveOccurred())
		err = store.Transaction(ctx, func(tx *comments.Store) error {
			if _, err := tx.Create(ctx, root, "one", "hash", event); err != nil {
				return err
			}
			second := root
			second.ID = "other"
			event.CommentID = second.ID
			_, err := other.Create(ctx, second, "two", "hash", event)
			return err
		})
		Expect(err).NotTo(HaveOccurred())
		events, err := store.Events(ctx, "tenant", root.Target.ScopeURI, 0, 10)
		Expect(err).NotTo(HaveOccurred())
		Expect(events).To(HaveLen(2))
		Expect(events[1].Sequence).To(Equal(int64(2)))
		Expect(events[1].CommentID).To(Equal(root.ID))
	})
	It("round trips binary attachments across caches and isolates tenants", func(ctx SpecContext) {
		data := []byte{0, 255, 10, 13, 0}
		Expect(store.Put(ctx, "tenant", "blob", data)).To(Succeed())
		opt.Cache = &git.Cache{Root: GinkgoT().TempDir()}
		other, err := comments.New(opt)
		Expect(err).NotTo(HaveOccurred())
		r, err := other.Open(ctx, "tenant", "blob")
		Expect(err).NotTo(HaveOccurred())
		Expect(io.ReadAll(r)).To(Equal(data))
		Expect(r.Close()).To(Succeed())
		_, err = other.Open(ctx, "another", "blob")
		Expect(err).To(MatchError(comments.ErrNotFound))
		Expect(other.Delete(ctx, "tenant", "blob")).To(Succeed())
	})
	It("leaves existing branches and HEAD alone and reports remote refusal", func(ctx SpecContext) {
		head := cmd("symbolic-ref", "HEAD")
		Expect(store.Create(ctx, root, "one", "hash", event)).To(Equal(root))
		Expect(cmd("symbolic-ref", "HEAD")).To(Equal(head))
		cmd("branch", "main", opt.Branch)
		main := cmd("rev-parse", "main")
		reject, err := exec.LookPath("false")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.MkdirAll(filepath.Join(dir, "hooks"), 0755)).To(Succeed())
		Expect(os.Symlink(reject, filepath.Join(dir, "hooks", "pre-receive"))).To(Succeed())
		_, err = store.Mutate(ctx, "tenant", root.ID, 1, func(current comments.Comment) (comments.Change, error) {
			current.Version++
			return comments.Change{Comment: current, Event: comments.Event{Kind: "update", CommentID: current.ID}}, nil
		})
		Expect(err).To(HaveOccurred())
		Expect(cmd("rev-parse", "main")).To(Equal(main))
		Expect(cmd("rev-parse", opt.Branch)).To(Equal(main))
	})
	It("rolls back all writes on error", func(ctx SpecContext) {
		err := store.Transaction(ctx, func(tx *comments.Store) error {
			_, err := tx.Create(context.Background(), root, "request", "hash", event)
			Expect(err).NotTo(HaveOccurred())
			return comments.ErrInvalid
		})
		Expect(err).To(MatchError(comments.ErrInvalid))
		Expect(cmd("for-each-ref")).To(BeEmpty())
	})
})
