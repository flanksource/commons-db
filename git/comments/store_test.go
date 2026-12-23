package comments_test

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync/atomic"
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
	It("attributes Git commits to the thread author, reply author and reviewer", func(ctx SpecContext) {
		log := func() string { return cmd("log", "-1", "--format=format:%an <%ae>%n%s%n%b", opt.Branch) }
		root.Author = comments.Actor{Kind: "user", ID: "ada@example.org", Label: "Ada Lovelace"}
		root.Body = "Please review.\n\nCheck the limits."
		event.Actor = comments.Actor{Kind: "user", ID: "importer"}
		_, err := store.Create(ctx, root, "req", "hash", event)
		Expect(err).NotTo(HaveOccurred())
		Expect(log()).To(Equal("Ada Lovelace <ada@example.org>\ncomments: created thread\nPlease review.\n\nCheck the limits.\n"))

		agent := comments.Actor{Kind: "agent", ID: "codex:session-1", Label: "Review Model"}
		_, err = store.Mutate(ctx, root.TenantID, root.ID, 1, func(r comments.Comment) (comments.Change, error) {
			r.Version++
			event.Kind, event.Actor = "reply", agent
			return comments.Change{Comment: r, Event: event, Message: &comments.Message{
				ID: "answer", Author: agent, Body: "Confirmed.\x1e\x00",
			}}, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(log()).To(MatchRegexp(`^Review Model <agent-[a-f0-9]+@git\.invalid>\ncomments: reply thread\nConfirmed\.\\x1e\\x00\n$`))

		_, err = store.Mutate(ctx, root.TenantID, root.ID, 2, func(r comments.Comment) (comments.Change, error) {
			r.Version++
			event.Kind, event.Actor = "resolve", comments.Actor{Kind: "user", ID: "grace"}
			return comments.Change{Comment: r, Event: event}, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(log()).To(MatchRegexp(`^grace <user-[a-f0-9]+@git\.invalid>\ncomments: resolve thread\n$`))
	})
	It("credits each author once in a batched import", func(ctx SpecContext) {
		Expect(store.Transaction(ctx, func(tx *comments.Store) error {
			for i, id := range []string{"first", "second", "third"} {
				root.ID, root.Body, event.CommentID = id, id, id
				root.Author = comments.Actor{Kind: "user", ID: "ada@example.org", Label: "Ada"}
				if i > 0 {
					root.Author = comments.Actor{Kind: "user", ID: "grace@example.org", Label: "Grace"}
				}
				if _, err := tx.Create(ctx, root, id, id, event); err != nil {
					return err
				}
			}
			return nil
		})).To(Succeed())
		Expect(cmd("log", "-1", "--format=format:%an <%ae>%n%B", opt.Branch)).To(Equal(
			"Ada <ada@example.org>\ncomments: batch 3 events\n\nfirst\n\nsecond\n\nthird\n\nCo-authored-by: Grace <grace@example.org>\n"))
	})
	DescribeTable("uses a Git-safe author name when publishing a comment", func(ctx SpecContext, id, label, author string) {
		root.Author = comments.Actor{Kind: "user", ID: id, Label: label}
		Expect(store.Create(ctx, root, "request", "hash", event)).To(Equal(root))
		Expect(cmd("log", "-1", "--format=format:%an <%ae>", opt.Branch)).To(MatchRegexp(author))
	},
		Entry("empty normalized label", "ada@example.org", "<>", `^ada@example\.org <ada@example\.org>$`),
		Entry("punctuation-only label", "ada@example.org", ":", `^ada@example\.org <ada@example\.org>$`),
		Entry("punctuation-only label and ID", ":", "<>", `^Git comments <user-[a-f0-9]+@git\.invalid>$`),
		Entry("interior punctuation", "ada@example.org", "Ada: Reviewer", `^Ada: Reviewer <ada@example\.org>$`),
	)
	It("shares a stale read across requests, advances from Git and guards writes", func(ctx SpecContext) {
		_, err := store.Create(ctx, root, "request", "hash", event)
		Expect(err).NotTo(HaveOccurred())
		var elapsed atomic.Int64
		start := time.Now()
		opt.Reads = comments.NewReadCache(func() time.Time { return start.Add(time.Duration(elapsed.Load())) })
		reader, err := comments.New(opt)
		Expect(err).NotTo(HaveOccurred())
		Expect(reader.Get(ctx, "tenant", root.ID)).To(Equal(root))
		edit := func(r comments.Comment) (comments.Change, error) {
			r.Version++
			r.Body = "updated"
			return comments.Change{Comment: r, Event: event}, nil
		}
		_, err = store.Mutate(ctx, "tenant", root.ID, 1, edit)
		Expect(err).NotTo(HaveOccurred())
		second, err := comments.New(opt)
		Expect(err).NotTo(HaveOccurred())
		Expect(second.Get(ctx, "tenant", root.ID)).To(Equal(root))
		elapsed.Store(int64(6 * time.Second))
		Expect(second.Get(ctx, "tenant", root.ID)).To(Equal(root))
		Eventually(func() int64 {
			item, err := reader.Get(ctx, "tenant", root.ID)
			Expect(err).NotTo(HaveOccurred())
			return item.Version
		}, 5*time.Second).Should(Equal(int64(2)))
		_, err = store.Mutate(ctx, "tenant", root.ID, 2, edit)
		Expect(err).NotTo(HaveOccurred())
		_, err = reader.Mutate(ctx, "tenant", root.ID, 2, edit)
		Expect(err).To(MatchError(comments.ErrConflict))
		_, err = reader.Mutate(ctx, "tenant", root.ID, 3, edit)
		Expect(err).NotTo(HaveOccurred())
		Expect(second.Get(ctx, "tenant", root.ID)).To(HaveField("Version", int64(4)))
	})
	It("serves a newly published snapshot without a second fetch", func(ctx SpecContext) {
		opt.Reads = comments.NewReadCache(nil)
		reader, err := comments.New(opt)
		Expect(err).NotTo(HaveOccurred())
		_, err = reader.Create(ctx, root, "req", "hash", event)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Rename(dir, filepath.Join(GinkgoT().TempDir(), "offline"))).To(Succeed())
		Expect(reader.Get(ctx, "tenant", root.ID)).To(Equal(root))
	})
	It("advances over a record separator in a commit subject", func(ctx SpecContext) {
		_, err := store.Create(ctx, root, "req", "hash", event)
		Expect(err).NotTo(HaveOccurred())
		opt.Reads = comments.NewReadCache(nil)
		reader, err := comments.New(opt)
		Expect(err).NotTo(HaveOccurred())
		Expect(reader.Get(ctx, "tenant", root.ID)).To(Equal(root))
		event.Kind = "edited\x1eextra"
		_, err = store.Mutate(ctx, "tenant", root.ID, 1, func(r comments.Comment) (comments.Change, error) {
			r.Version++
			return comments.Change{Comment: r, Event: event}, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(reader.Transaction(ctx, func(tx *comments.Store) error {
			Expect(tx.Get(ctx, "tenant", root.ID)).To(HaveField("Version", int64(2)))
			return nil
		})).To(Succeed())
	})
	It("advances quoted thread and attachment paths and detects deleted blobs", func(ctx SpecContext) {
		root.ID = "a\"b\t "
		event.CommentID = root.ID
		_, err := store.Create(ctx, root, "req", "hash", event)
		Expect(err).NotTo(HaveOccurred())
		opt.Reads = comments.NewReadCache(nil)
		reader, err := comments.New(opt)
		Expect(err).NotTo(HaveOccurred())
		Expect(reader.Get(ctx, "tenant", root.ID)).To(Equal(root))
		edit := func(r comments.Comment) (comments.Change, error) {
			r.Version++
			return comments.Change{Comment: r, Event: event}, nil
		}
		_, err = store.Mutate(ctx, "tenant", root.ID, 1, edit)
		Expect(err).NotTo(HaveOccurred())
		Expect(store.Put(ctx, "tenant", root.ID, []byte("data"))).To(Succeed())
		_, err = reader.Mutate(ctx, "tenant", root.ID, 1, edit)
		Expect(err).To(MatchError(comments.ErrConflict))
		data, err := reader.Open(ctx, "tenant", root.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(io.ReadAll(data)).To(Equal([]byte("data")))
		Expect(data.Close()).To(Succeed())
		Expect(store.Delete(ctx, "tenant", root.ID)).To(Succeed())
		Expect(reader.Delete(ctx, "tenant", root.ID)).To(MatchError(comments.ErrNotFound))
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
		Expect(store.TenantEvents(ctx, "tenant", 1, 1)).To(Equal(events[1:]))
		Expect(store.TenantEvents(ctx, "other", 0, 1)).To(BeEmpty())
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
	It("applies message edits and deletions and rejects unknown messages", func(ctx SpecContext) {
		root.Messages = []comments.Message{{ID: "a", Body: "one"}, {ID: "b", Body: "two"}}
		Expect(store.Create(ctx, root, "request", "hash", event)).To(Equal(root))
		change := func(edit []comments.Message, del string) func(comments.Comment) (comments.Change, error) {
			return func(current comments.Comment) (comments.Change, error) {
				current.Version++
				return comments.Change{Comment: current, EditMessages: edit, DeleteMessageID: del, Event: comments.Event{CommentID: root.ID, Kind: "edit"}}, nil
			}
		}
		out, err := store.Mutate(ctx, "tenant", root.ID, 1, change([]comments.Message{{ID: "a", Body: "edited"}}, "b"))
		Expect(err).NotTo(HaveOccurred())
		Expect(out.Messages).To(Equal([]comments.Message{{ID: "a", Body: "edited"}}))
		_, err = store.Mutate(ctx, "tenant", root.ID, 2, change([]comments.Message{{ID: "missing"}}, ""))
		Expect(err).To(MatchError(comments.ErrNotFound))
		_, err = store.Mutate(ctx, "tenant", root.ID, 2, change(nil, "missing"))
		Expect(err).To(MatchError(comments.ErrNotFound))
		Expect(store.Get(ctx, "tenant", root.ID)).To(HaveField("Messages", out.Messages))
	})
	It("lists non-object selectors and matches target prefixes at directory boundaries", func(ctx SpecContext) {
		root.Target.URI = "oipa://example/files/foo/a.txt"
		root.Target.Selector = []byte("[]")
		Expect(store.Create(ctx, root, "one", "hash", event)).To(Equal(root))
		sibling := root
		sibling.ID = "sibling"
		sibling.Target.URI = "oipa://example/files/foobar/a.txt"
		sibling.Target.Selector = []byte(`{"scale": 1e1000, "kind": "region"}`)
		event.CommentID = sibling.ID
		Expect(store.Create(ctx, sibling, "two", "hash", event)).To(Equal(sibling))
		ids := func(prefix string, kind ...string) []string {
			list, err := store.List(ctx, "tenant", comments.Filter{ScopeURI: root.Target.ScopeURI, TargetPrefix: prefix, Kind: kind, Limit: 10})
			Expect(err).NotTo(HaveOccurred())
			out := []string{}
			for _, c := range list {
				out = append(out, c.ID)
			}
			return out
		}
		Expect(ids("oipa://example/files/foo/")).To(Equal([]string{root.ID}))
		Expect(ids("oipa://example/files/foo")).To(Equal([]string{root.ID}))
		Expect(ids("")).To(Equal([]string{sibling.ID, root.ID}))
		Expect(ids("", "image")).To(Equal([]string{sibling.ID}))
		Expect(ids("", "file")).To(Equal([]string{root.ID}))
	})
	It("drops an attachment added and deleted within one transaction", func(ctx SpecContext) {
		Expect(store.Transaction(ctx, func(tx *comments.Store) error {
			if _, err := tx.Create(ctx, root, "request", "hash", event); err != nil {
				return err
			}
			if err := tx.Put(ctx, "tenant", "blob", []byte("data")); err != nil {
				return err
			}
			return tx.Delete(ctx, "tenant", "blob")
		})).To(Succeed())
		_, err := store.Open(ctx, "tenant", "blob")
		Expect(err).To(MatchError(comments.ErrNotFound))
	})
	It("rejects deleting an attachment replaced concurrently", func(ctx SpecContext) {
		Expect(store.Put(ctx, "tenant", "blob", []byte("first"))).To(Succeed())
		fresh := func() *comments.Store {
			opt.Cache = &git.Cache{Root: GinkgoT().TempDir()}
			s, err := comments.New(opt)
			Expect(err).NotTo(HaveOccurred())
			return s
		}
		writer, other := fresh(), fresh()
		err := writer.Transaction(ctx, func(tx *comments.Store) error {
			if err := tx.Delete(ctx, "tenant", "blob"); err != nil {
				return err
			}
			if err := other.Delete(ctx, "tenant", "blob"); err != nil {
				return err
			}
			return other.Put(ctx, "tenant", "blob", []byte("second"))
		})
		Expect(err).To(MatchError(comments.ErrConflict))
		r, err := fresh().Open(ctx, "tenant", "blob")
		Expect(err).NotTo(HaveOccurred())
		Expect(io.ReadAll(r)).To(Equal([]byte("second")))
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
	DescribeTable("lists threads with arbitrary selectors", func(ctx SpecContext, selector, kind string) {
		root.Target.Selector = []byte(selector)
		_, err := store.Create(ctx, root, "request", "hash", event)
		Expect(err).NotTo(HaveOccurred())
		filter := comments.Filter{ScopeURI: root.Target.ScopeURI, Limit: 1}
		Expect(store.List(ctx, "tenant", filter)).To(HaveLen(1))
		filter.Kind = []string{kind}
		Expect(store.List(ctx, "tenant", filter)).To(HaveLen(1))
	}, Entry("array", "[1,2]", "page"), Entry("opaque kind", `{"kind":42}`, "page"), Entry("region", `{"kind":"region"}`, "image"))

	It("persists message edits and deletions alongside new replies and attachments", func(ctx SpecContext) {
		root.Messages = []comments.Message{{ID: "remove"}, {ID: "keep", Body: "old"}}
		Expect(store.Create(ctx, root, "request", "hash", event)).To(Equal(root))
		edited := comments.Message{ID: "keep", Body: "edited"}
		reply := comments.Message{ID: "new", Author: comments.Actor{Kind: "user", ID: "ada@example.org"}, Body: "answer"}
		file := comments.Attachment{ID: "attachment"}
		_, err := store.Mutate(ctx, "tenant", root.ID, 1, func(c comments.Comment) (comments.Change, error) {
			c.Version++
			c.Body = "updated root"
			return comments.Change{Comment: c, EditMessages: []comments.Message{edited}, DeleteMessageID: "remove",
				Message: &reply, Attachment: &file, Event: comments.Event{CommentID: c.ID, Kind: "update"}}, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(cmd("log", "-1", "--format=format:%ae%n%b", opt.Branch)).To(Equal("ada@example.org\nanswer\n\nedited\n\nupdated root\n"))
		root.Version++
		root.Body = "updated root"
		root.Messages = []comments.Message{edited, reply}
		root.Attachments = []comments.Attachment{file}
		Expect(store.Get(ctx, "tenant", root.ID)).To(Equal(root))
	})

	It("validates a deletion against the messages before the callback", func(ctx SpecContext) {
		root.Messages = []comments.Message{{ID: "remove"}, {ID: "keep"}}
		Expect(store.Create(ctx, root, "request", "hash", event)).To(Equal(root))
		_, err := store.Mutate(ctx, "tenant", root.ID, 1, func(c comments.Comment) (comments.Change, error) {
			c.Version++
			c.Messages = slices.Delete(c.Messages, 0, 1)
			return comments.Change{Comment: c, DeleteMessageID: "remove", Event: comments.Event{CommentID: c.ID, Kind: "delete-reply"}}, nil
		})
		Expect(err).NotTo(HaveOccurred())
		root.Version++
		root.Messages = root.Messages[1:]
		Expect(store.Get(ctx, "tenant", root.ID)).To(Equal(root))
	})

	DescribeTable("rejects invalid UTF-8 request fields before publishing", func(ctx SpecContext, key, hash string) {
		_, err := store.Create(ctx, root, key, hash, event)
		Expect(err).To(MatchError(comments.ErrInvalid))
		Expect(cmd("for-each-ref")).To(BeEmpty())
	}, Entry("key", "request\xff", "hash"), Entry("hash", "request", "hash\xff"))

	It("rejects invalid UTF-8 thread IDs before deriving Git paths", func(ctx SpecContext) {
		root.ID = "thread\xff"
		event.CommentID = root.ID
		_, err := store.Create(ctx, root, "request", "hash", event)
		Expect(err).To(MatchError(comments.ErrInvalid))
		Expect(cmd("for-each-ref")).To(BeEmpty())
	})

	It("rejects invalid UTF-8 tenant IDs before publishing a manifest", func(ctx SpecContext) {
		root.TenantID = "tenant\xff"
		_, err := store.Create(ctx, root, "request", "hash", event)
		Expect(err).To(MatchError(comments.ErrInvalid))
		Expect(cmd("for-each-ref")).To(BeEmpty())
	})

	It("rejects scope changes that would reroute earlier events", func(ctx SpecContext) {
		Expect(store.Create(ctx, root, "request", "hash", event)).To(Equal(root))
		_, err := store.Mutate(ctx, "tenant", root.ID, 1, func(c comments.Comment) (comments.Change, error) {
			c.Version++
			c.Target.ScopeURI = "oipa://other"
			return comments.Change{Comment: c, Event: comments.Event{CommentID: c.ID, Kind: "move"}}, nil
		})
		Expect(err).To(MatchError(comments.ErrInvalid))
		Expect(store.Events(ctx, "tenant", root.Target.ScopeURI, 0, 10)).To(HaveLen(1))
	})

	It("drops cancelled additions and publishes remaining changes", func(ctx SpecContext) {
		Expect(store.Put(ctx, "tenant", "existing", []byte("old"))).To(Succeed())
		Expect(store.Transaction(ctx, func(tx *comments.Store) error {
			Expect(tx.Put(ctx, "tenant", "temporary", []byte("temp"))).To(Succeed())
			Expect(tx.Delete(ctx, "tenant", "temporary")).To(Succeed())
			return tx.Delete(ctx, "tenant", "existing")
		})).To(Succeed())
		_, err := store.Open(ctx, "tenant", "existing")
		Expect(err).To(MatchError(comments.ErrNotFound))
	})

	DescribeTable("retries attachment deletions by content", func(ctx SpecContext, replace bool) {
		other, err := comments.New(opt)
		Expect(err).NotTo(HaveOccurred())
		writer := store
		if replace {
			writer = other
		}
		Expect(writer.Put(ctx, "tenant", "blob", []byte("original"))).To(Succeed())
		err = store.Transaction(ctx, func(tx *comments.Store) error {
			Expect(tx.Delete(ctx, "tenant", "blob")).To(Succeed())
			if !replace {
				return other.Put(ctx, "tenant", "unrelated", []byte("other"))
			}
			return other.Transaction(ctx, func(second *comments.Store) error {
				Expect(second.Delete(ctx, "tenant", "blob")).To(Succeed())
				return second.Put(ctx, "tenant", "blob", []byte("replacement"))
			})
		})
		if replace {
			Expect(err).To(MatchError(comments.ErrConflict))
			reader, err := store.Open(ctx, "tenant", "blob")
			Expect(err).NotTo(HaveOccurred())
			defer reader.Close()
			Expect(io.ReadAll(reader)).To(Equal([]byte("replacement")))
		} else {
			Expect(err).NotTo(HaveOccurred())
			_, err = store.Open(ctx, "tenant", "blob")
			Expect(err).To(MatchError(comments.ErrNotFound))
		}
	}, Entry("protects lazy replacements", true), Entry("allows unchanged cached bytes", false))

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
