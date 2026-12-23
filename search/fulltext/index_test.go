package fulltext_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/search"
	"github.com/flanksource/commons-db/search/fulltext"
)

func TestFullText(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Full-text search")
}

func doc(id, title, body string) fulltext.Doc {
	return fulltext.Doc{Hit: search.Hit{ID: id, Title: title}, Body: body}
}

var docs = []fulltext.Doc{
	doc("GL.1", "Post the premium", "Raise a ledger posting when the scheme's invoice is raised through ManageSchemeBilling"),
	doc("GL.2", "Pay the commission", "Pay each agent's commission and post the withholding tax"),
	doc("GL.3", "Lapse a policy", "A policy lapses once two premiums are missed"),
	doc("GL.4", "Refund", "Credit note 8f14e45f-ea1d-4c57-b2d0-5f8ce60bcbb7 for the scheme"),
}

// meaning embeds a text as the topics it names, so that words of one topic are near.
type meaning struct {
	mu      sync.Mutex
	model   string
	err     error
	texts   int
	blocked chan struct{}
}

func (m *meaning) Model(context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.model, nil
}

func (m *meaning) rename(model string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.model = model
}

func (m *meaning) fail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

func (m *meaning) Embed(ctx context.Context, request fulltext.EmbedRequest) ([][]float32, error) {
	if m.blocked != nil && !request.Query {
		select {
		case <-m.blocked:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, m.err
	}
	m.texts += len(request.Texts)
	out := make([][]float32, len(request.Texts))
	for i, text := range request.Texts {
		out[i] = []float32{0, 0, 1}
		for at, topic := range [][]string{{"lapse", "terminated"}, {"commission", "broker"}} {
			for _, word := range topic {
				if strings.Contains(strings.ToLower(text), word) {
					out[i] = []float32{0, 0, 0}
					out[i][at] = 1
				}
			}
		}
	}
	return out, nil
}

var _ = Describe("a full-text index", func() {
	ctx := context.Background()
	open := func(options fulltext.Options) *fulltext.Index {
		GinkgoHelper()
		index, err := fulltext.Open(options)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(index.Close)
		return index
	}
	ids := func(index *fulltext.Index, text string) []string {
		GinkgoHelper()
		hits, err := index.Search(ctx, fulltext.Query{Scope: "dev", Kind: "rule", Text: text})
		var degraded *search.Degraded
		if !errors.As(err, &degraded) {
			Expect(err).NotTo(HaveOccurred())
		}
		out := []string{}
		for _, hit := range hits {
			out = append(out, hit.ID)
		}
		return out
	}

	Describe("by words", func() {
		var index *fulltext.Index
		BeforeEach(func() {
			index = open(fulltext.Options{})
			Expect(index.Sync(ctx, "dev", "rule", docs)).To(Succeed())
		})

		DescribeTable("finds", func(text string, want ...string) { Expect(ids(index, text)).To(HaveExactElements(want)) },
			Entry("another form of a word", "lapsing", "GL.3"),
			Entry("a word a name holds", "billing", "GL.1"),
			Entry("a word still being typed", "withh", "GL.2"),
			Entry("every word before any word", "premium lapse", "GL.3"),
			Entry("a title match first", "premium", "GL.1", "GL.3"),
			Entry("the rarest words first when no record holds all", "why did the withholding of the scheme fail", "GL.2", "GL.1", "GL.4"),
			Entry("a pattern, as written", "%SchemeBill%", "GL.1"),
			Entry("no GUID", "8f14e45f-ea1d-4c57-b2d0-5f8ce60bcbb7"),
			Entry("syntax as text", `invoice" OR (NEAR*`, "GL.1"),
			Entry("nothing", "xyzzy"),
			Entry("a name in lower case", "manageschemebilling", "GL.1"),
			Entry("the middle of a word", "olding", "GL.2"),
			Entry("the middle of a word with that of a short one", "olding ax", "GL.2"),
			Entry("no middle of a word when a short one is missing", "olding xq"),
			Entry("the middle of a word repeated more often than words are searched for", strings.Repeat("olding ", 101), "GL.2"),
			Entry("names and words together", "schemebilling invoice", "GL.1"),
			Entry("an id before what else holds it", "gl.3", "GL.3"),
			Entry("part of an id", "GL.", "GL.1", "GL.2", "GL.3", "GL.4"),
			Entry("a misspelled word", "comission", "GL.2"),
			Entry("a misspelled word among others", "agent witholding", "GL.2"),
			Entry("swapped letters", "ivnoice", "GL.1"),
			Entry("a misspelled word when no record holds all", "comission xyzzy", "GL.2"),
			Entry("what the words as typed do find, not what they may misspell", "scheme broken comission", "GL.4", "GL.1"),
			Entry("no guess at a short word", "txa"),
			Entry("a pattern of short parts", "%GL%3%", "GL.3"),
			Entry("a pattern with a GUID", "%8f14e45f-ea1d%", "GL.4"),
		)

		It("finds a record by an id that is or holds a GUID, in its own scope and kind", func() {
			const guid = "8f14e45f-ea1d-4c57-b2d0-5f8ce60bcbb7"
			held := append(docs[:4:4], doc(guid, "Bare", ""), doc("REQ-"+guid, "Prefixed", ""))
			Expect(index.Sync(ctx, "dev", "rule", held)).To(Succeed())
			Expect(index.Sync(ctx, "qa", "rule", held)).To(Succeed())
			Expect(index.Sync(ctx, "dev", "test", held)).To(Succeed())
			Expect([][]string{ids(index, guid), ids(index, " "+strings.ToUpper(guid)+" "), ids(index, "REQ-"+guid)}).
				To(Equal([][]string{{guid}, {guid}, {"REQ-" + guid}}))
		})

		It("lets a word some record holds stand,although another is near it", func() {
			Expect(index.Sync(ctx, "dev", "test", []fulltext.Doc{doc("T.1", "Lapsed", "")})).To(Succeed())
			Expect(index.Sync(ctx, "dev", "rule", []fulltext.Doc{doc("GL.5", "Elapsed", "")})).To(Succeed())
			Expect(ids(index, "lapsed")).To(Equal([]string{"GL.5"}), "as part of a word")
			Expect(index.Sync(ctx, "dev", "rule", []fulltext.Doc{doc("GL.5", "Lapped", "")})).To(Succeed())
			Expect(ids(index, "lapsed")).To(BeEmpty())
		})

		It("limits, and keeps scopes and kinds apart", func() {
			Expect(index.Sync(ctx, "qa", "rule", docs[:1])).To(Succeed())
			Expect(index.Sync(ctx, "dev", "test", docs[:1])).To(Succeed())
			Expect(ids(index, "invoice")).To(Equal([]string{"GL.1"}))
			Expect(index.Search(ctx, fulltext.Query{Scope: "dev", Kind: "rule", Text: "premium", Limit: 1})).To(HaveLen(1))
		})

		It("follows changes and removals, and refuses an id twice", func() {
			Expect(index.Sync(ctx, "dev", "rule", []fulltext.Doc{docs[1], doc("GL.3", "Reinstate a policy", "")})).To(Succeed())
			Expect([][]string{ids(index, "invoice"), ids(index, "lapse"), ids(index, "reinstate")}).To(Equal([][]string{{}, {}, {"GL.3"}}))
			Expect(index.Sync(ctx, "dev", "rule", []fulltext.Doc{docs[1], docs[1]})).To(MatchError(ContainSubstring("listed twice")))
			Expect(ids(index, "commission")).To(Equal([]string{"GL.2"}), "a refused sync changes nothing")
		})
	})

	Describe("by meaning", func() {
		var embedder *meaning
		BeforeEach(func() { embedder = &meaning{model: "topics"} })
		terminated := fulltext.Query{Scope: "dev", Kind: "rule", Text: "terminated"}

		It("finds a record sharing no word, once every record is embedded", func() {
			embedder.blocked = make(chan struct{})
			index := open(fulltext.Options{Embedder: embedder})
			Expect(index.Sync(ctx, "dev", "rule", docs)).To(Succeed())
			hits, err := index.Search(ctx, terminated)
			Expect(hits).To(BeEmpty())
			Expect(err).To(MatchError(ContainSubstring("being prepared: 0 of 4")))
			close(embedder.blocked)
			Eventually(func() []string { return ids(index, "terminated") }).Should(HaveLen(4))
			Expect(ids(index, "terminated")[0]).To(Equal("GL.3"))
		})

		It("keeps to the records holding every word when there are some", func() {
			index := open(fulltext.Options{Embedder: embedder})
			Expect(index.Sync(ctx, "dev", "rule", docs)).To(Succeed())
			Expect(ids(index, "withholding")).To(Equal([]string{"GL.2"}))
		})

		It("does not take a record without a short word for one holding every word", func() {
			index := open(fulltext.Options{Embedder: embedder})
			Expect(index.Sync(ctx, "dev", "rule", docs)).To(Succeed())
			Eventually(func() []string { return ids(index, "lapse ox") }).Should(HaveLen(4))
		})

		It("keeps scopes and kinds apart whatever characters they hold", func() {
			index := open(fulltext.Options{Embedder: embedder})
			Expect(index.Sync(ctx, "a\x1fb", "c", docs[2:3])).To(Succeed())
			Expect(index.Sync(ctx, "a", "b\x1fc", docs[1:2])).To(Succeed())
			found := func(scope string, kind search.Kind) func() ([]search.Hit, error) {
				return func() ([]search.Hit, error) {
					return index.Search(ctx, fulltext.Query{Scope: scope, Kind: kind, Text: "terminated"})
				}
			}
			Eventually(found("a\x1fb", "c")).Should(ConsistOf(HaveField("ID", "GL.3")))
			Eventually(found("a", "b\x1fc")).Should(ConsistOf(HaveField("ID", "GL.2")))
		})

		It("ranks a record near in meaning before the ones sharing a word that says little", func() {
			index := open(fulltext.Options{Embedder: embedder})
			held := []fulltext.Doc{docs[2]}
			for n := range 60 {
				held = append(held, doc(fmt.Sprintf("X.%02d", n), "Run after the close", strings.Repeat("filler ", n)))
			}
			Expect(index.Sync(ctx, "dev", "rule", held)).To(Succeed())
			Eventually(func() []string { return ids(index, "terminated after") }).Should(And(
				HaveLen(61), HaveExactElements(append([]any{"GL.3", "X.00"}, slices.Repeat([]any{HavePrefix("X.")}, 59)...)...)))
		})

		It("answers by words, saying why, while the embedder fails, and recovers", func() {
			embedder.fail(errors.New("plugin exited"))
			index := open(fulltext.Options{Embedder: embedder})
			Expect(index.Sync(ctx, "dev", "rule", docs)).To(Succeed())
			ask := func() error {
				_, err := index.Search(ctx, terminated)
				return err
			}
			Eventually(ask).Should(MatchError(ContainSubstring("plugin exited")))
			embedder.fail(nil)
			Expect(index.Sync(ctx, "dev", "rule", docs)).To(Succeed())
			Eventually(ask).Should(Succeed())
		})

		It("keeps vectors over a restart, until the model or the text changes", func() {
			path := filepath.Join(GinkgoT().TempDir(), "sub", "index.db")
			embedded := func(model string, docs []fulltext.Doc) int {
				GinkgoHelper()
				e := &meaning{model: model}
				index, err := fulltext.Open(fulltext.Options{VectorPath: path, Embedder: e})
				Expect(err).NotTo(HaveOccurred())
				Expect(index.Sync(ctx, "dev", "rule", docs)).To(Succeed())
				Eventually(func() error { _, err := index.Search(ctx, terminated); return err }).Should(Succeed())
				Expect(index.Close()).To(Succeed())
				return e.texts - 1
			}
			Expect(embedded("topics", docs)).To(Equal(4))
			Expect(embedded("topics", docs)).To(Equal(0))
			Expect(embedded("topics", append(docs[:3:3], doc("GL.9", "New", "")))).To(Equal(1))
			Expect(embedded("topics-2", docs)).To(Equal(4))
		})
	})

	It("ranks by the nearest part of a long record, forgetting the ones removed", func() {
		embedder := &meaning{model: "topics"}
		index := open(fulltext.Options{Embedder: embedder})
		long := doc("LONG", "Long", strings.Repeat("filler ", 300)+"broker")
		Expect(index.Sync(ctx, "dev", "rule", append(docs[2:4:4], long))).To(Succeed())
		nearest := func(text string) func() string {
			return func() string { return strings.Join(ids(index, text), " ") }
		}
		Eventually(nearest("commission")).Should(HavePrefix("LONG "))
		Expect(index.Sync(ctx, "dev", "rule", docs[2:4])).To(Succeed())
		Eventually(nearest("commission")).ShouldNot(ContainSubstring("LONG"))
		Eventually(nearest("terminated")).Should(HavePrefix("GL.3 "))
	})

	It("embeds again when the model changes under it", func() {
		embedder := &meaning{model: "topics"}
		index := open(fulltext.Options{Embedder: embedder})
		Expect(index.Sync(ctx, "dev", "rule", docs)).To(Succeed())
		terminated := func() error {
			_, err := index.Search(ctx, fulltext.Query{Scope: "dev", Kind: "rule", Text: "terminated"})
			return err
		}
		Eventually(terminated).Should(Succeed())
		embedder.rename("topics-2")
		Expect(terminated()).To(MatchError(ContainSubstring("being prepared")))
		Eventually(terminated).Should(Succeed())
	})

	It("shares the vectors, and not the records, of processes using one file", func() {
		path := filepath.Join(GinkgoT().TempDir(), "vectors.db")
		first, second := &meaning{model: "topics"}, &meaning{model: "topics"}
		one, two := open(fulltext.Options{VectorPath: path, Embedder: first}), open(fulltext.Options{VectorPath: path, Embedder: second})
		ready := func(index *fulltext.Index) func() error {
			return func() error {
				_, err := index.Search(ctx, fulltext.Query{Scope: "dev", Kind: "rule", Text: "terminated"})
				return err
			}
		}
		Expect(one.Sync(ctx, "dev", "rule", docs)).To(Succeed())
		Eventually(ready(one)).Should(Succeed())
		Expect(two.Sync(ctx, "dev", "rule", docs[:2])).To(Succeed())
		Eventually(ready(two)).Should(Succeed())
		Expect(second.texts).To(Equal(1), "only what was searched for")
		Expect(ids(one, "invoice")).To(Equal([]string{"GL.1"}))
		Expect(ids(one, "lapses")).To(Equal([]string{"GL.3"}))
		Expect(two.Sync(ctx, "dev", "rule", nil)).To(Succeed())
		Consistently(ready(one), "200ms").Should(Succeed())
	})

	It("refuses a vector file that is none", func() {
		path := filepath.Join(GinkgoT().TempDir(), "vectors.db")
		Expect(os.WriteFile(path, []byte(strings.Repeat("not a database ", 100)), 0o600)).To(Succeed())
		_, err := fulltext.Open(fulltext.Options{VectorPath: path})
		Expect(err).To(MatchError(ContainSubstring(path)))
	})

	Describe("saved to a file", func() {
		var path string
		BeforeEach(func() { path = filepath.Join(GinkgoT().TempDir(), "sub", "index.db") })
		saved := func(options fulltext.Options, docs []fulltext.Doc) {
			GinkgoHelper()
			options.IndexPath = path
			index, err := fulltext.Open(options)
			Expect(err).NotTo(HaveOccurred())
			Expect(index.Sync(ctx, "dev", "rule", docs)).To(Succeed())
			if options.Embedder != nil {
				Eventually(func() error {
					_, err := index.Search(ctx, fulltext.Query{Scope: "dev", Kind: "rule", Text: "terminated"})
					return err
				}).Should(Succeed())
			}
			Expect(index.Close()).To(Succeed())
		}

		It("answers from the records of the last process, and follows changes to them", func() {
			saved(fulltext.Options{}, docs)
			index := open(fulltext.Options{IndexPath: path})
			Expect([][]string{ids(index, "lapsing"), ids(index, "olding"), ids(index, "comission"), ids(index, "%SchemeBill%")}).
				To(Equal([][]string{{"GL.3"}, {"GL.2"}, {"GL.2"}, {"GL.1"}}))
			Expect(index.Sync(ctx, "dev", "rule", docs[:1])).To(Succeed())
			Expect([][]string{ids(index, "invoice"), ids(index, "lapsing"), ids(index, "olding")}).To(Equal([][]string{{"GL.1"}, {}, {}}))
		})

		It("keeps the vectors searched, of the same model only", func() {
			saved(fulltext.Options{Embedder: &meaning{model: "topics"}}, docs)
			same, other := &meaning{model: "topics"}, &meaning{model: "topics-2"}
			index := open(fulltext.Options{IndexPath: path, Embedder: same})
			Expect(ids(index, "terminated")[0]).To(Equal("GL.3"), "at once")
			Expect(same.texts).To(Equal(1), "only what was searched for")
			changed := open(fulltext.Options{IndexPath: path, Embedder: other})
			_, err := changed.Search(ctx, fulltext.Query{Scope: "dev", Kind: "rule", Text: "terminated"})
			Expect(err).To(MatchError(ContainSubstring("being prepared")))
			Eventually(func() []string { return ids(changed, "terminated") }).Should(HaveLen(4))
		})

		It("is saved shortly after a change, without closing, for its owner only", func() {
			DeferCleanup(fulltext.SetSaveDelay(10 * time.Millisecond))
			index := open(fulltext.Options{IndexPath: path})
			Expect(index.Sync(ctx, "dev", "rule", docs)).To(Succeed())
			Eventually(path).Should(BeAnExistingFile())
			file, err := os.Stat(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(file.Mode().Perm()).To(Equal(os.FileMode(0o600)))
			Expect(ids(open(fulltext.Options{IndexPath: path}), "lapsing")).To(Equal([]string{"GL.3"}))
			Expect(filepath.Glob(filepath.Join(filepath.Dir(path), "*"))).To(Equal([]string{path}), "nothing left beside it")
		})

		It("is not written again when nothing changed", func() {
			saved(fulltext.Options{}, docs)
			before, err := os.Stat(path)
			Expect(err).NotTo(HaveOccurred())
			saved(fulltext.Options{}, docs)
			after, err := os.Stat(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.SameFile(before, after)).To(BeTrue())
		})

		It("is written again when its file is a day old, although nothing changed", func() {
			saved(fulltext.Options{}, docs)
			old := time.Now().Add(-25 * time.Hour)
			Expect(os.Chtimes(path, old, old)).To(Succeed())
			saved(fulltext.Options{}, docs)
			file, err := os.Stat(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(file.ModTime()).To(BeTemporally("~", time.Now(), time.Minute))
		})

		It("is saved once it can be, after a save that failed", func() {
			DeferCleanup(fulltext.SetSaveDelay(10 * time.Millisecond))
			folder := filepath.Dir(path)
			Expect(os.WriteFile(folder, nil, 0o600)).To(Succeed())
			var failures atomic.Int32
			index := open(fulltext.Options{IndexPath: path, OnError: func(error) { failures.Add(1) }})
			Expect(index.Sync(ctx, "dev", "rule", docs)).To(Succeed())
			Eventually(failures.Load).Should(BeNumerically(">=", 2))
			Expect(os.Remove(folder)).To(Succeed())
			Eventually(path).Should(BeAnExistingFile())
		})

		It("goes on embedding the records the last process had not finished", func() {
			held := make([]fulltext.Doc, 20)
			for n := range held {
				held[n] = doc(fmt.Sprintf("D.%02d", n), "Record", fmt.Sprintf("number %d", n))
			}
			search := func(index *fulltext.Index) func() error {
				return func() error {
					_, err := index.Search(ctx, fulltext.Query{Scope: "dev", Kind: "rule", Text: "terminated"})
					return err
				}
			}
			stuck := &meaning{model: "topics", blocked: make(chan struct{})}
			index, err := fulltext.Open(fulltext.Options{IndexPath: path, Embedder: stuck})
			Expect(err).NotTo(HaveOccurred())
			Expect(index.Sync(ctx, "dev", "rule", held)).To(Succeed())
			stuck.blocked <- struct{}{}
			Eventually(search(index)).Should(MatchError(ContainSubstring("16 of 20")))
			Expect(index.Close()).To(Succeed())
			Eventually(search(open(fulltext.Options{IndexPath: path, Embedder: &meaning{model: "topics"}}))).Should(Succeed())
		})

		It("starts empty, saying why, from a file that is none, and replaces it", func() {
			Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
			Expect(os.WriteFile(path, []byte(strings.Repeat("not a database ", 100)), 0o600)).To(Succeed())
			var reported []error
			index, err := fulltext.Open(fulltext.Options{IndexPath: path, OnError: func(err error) { reported = append(reported, err) }})
			Expect(err).NotTo(HaveOccurred())
			Expect(reported).To(ConsistOf(MatchError(ContainSubstring(path))))
			Expect(index.Sync(ctx, "dev", "rule", docs)).To(Succeed())
			Expect(index.Close()).To(Succeed())
			Expect(ids(open(fulltext.Options{IndexPath: path}), "lapsing")).To(Equal([]string{"GL.3"}))
		})

		It("starts empty from a damaged database, saying why", func() {
			saved(fulltext.Options{}, docs)
			raw, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(path, append(raw[:100:100], make([]byte, 5000)...), 0o600)).To(Succeed())
			var reported []error
			index := open(fulltext.Options{IndexPath: path, OnError: func(err error) { reported = append(reported, err) }})
			Expect(reported).To(HaveLen(1))
			Expect(ids(index, "lapsing")).To(BeEmpty())
			Expect(index.Sync(ctx, "dev", "rule", docs)).To(Succeed())
			Expect(ids(index, "lapsing")).To(Equal([]string{"GL.3"}))
		})

		It("starts empty from the file of another version of the index", func() {
			saved(fulltext.Options{}, docs)
			Expect(fulltext.LoadSaved(path)).To(Succeed())
			raw, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			raw[63]++ // the last byte of the user version in the header of an SQLite file
			Expect(os.WriteFile(path, raw, 0o600)).To(Succeed())
			Expect(ids(open(fulltext.Options{IndexPath: path}), "lapsing")).To(BeEmpty())
			Expect(fulltext.LoadSaved(path)).To(MatchError(ContainSubstring("another version")), "one that replaced the file looked at")
		})

		It("forgets records not read for a month", func() {
			saved(fulltext.Options{}, docs)
			db, err := sql.Open("sqlite", path)
			Expect(err).NotTo(HaveOccurred())
			_, err = db.Exec("UPDATE reads SET at = at - 31 * 24 * 3600")
			Expect(errors.Join(err, db.Close())).NotTo(HaveOccurred())
			Expect(ids(open(fulltext.Options{IndexPath: path}), "lapsing")).To(BeEmpty())
		})

		It("refuses one file for both the index and the vectors", func() {
			_, err := fulltext.Open(fulltext.Options{IndexPath: path, VectorPath: path})
			Expect(err).To(MatchError(ContainSubstring("same file")))
		})

		It("refuses one file named in two ways", func() {
			folder, err := os.Getwd()
			Expect(err).NotTo(HaveOccurred())
			relative, err := filepath.Rel(folder, path)
			Expect(err).NotTo(HaveOccurred())
			_, err = fulltext.Open(fulltext.Options{IndexPath: relative, VectorPath: path})
			Expect(err).To(MatchError(ContainSubstring("same file")), "a relative path")

			linked := filepath.Join(GinkgoT().TempDir(), "folder")
			Expect(os.Symlink(GinkgoT().TempDir(), linked)).To(Succeed())
			target, err := filepath.EvalSymlinks(linked)
			Expect(err).NotTo(HaveOccurred())
			_, err = fulltext.Open(fulltext.Options{IndexPath: filepath.Join(linked, "new.db"), VectorPath: filepath.Join(target, "new.db")})
			Expect(err).To(MatchError(ContainSubstring("same file")), "a new file in a linked folder")

			saved(fulltext.Options{}, docs)
			link := filepath.Join(GinkgoT().TempDir(), "vectors.db")
			Expect(os.Symlink(path, link)).To(Succeed())
			_, err = fulltext.Open(fulltext.Options{IndexPath: path, VectorPath: link})
			Expect(err).To(MatchError(ContainSubstring("same file")), "a link")
		})

		It("drops the records of a source that has none any more", func() {
			saved(fulltext.Options{}, docs)
			none := fmt.Errorf("no specs are configured: %w", search.ErrUnsupported)
			source := fulltext.Source{Index: open(fulltext.Options{IndexPath: path}), SourceName: "specs", SourceKind: "rule", Scope: "dev", MaxAge: time.Hour, Wait: 10 * time.Second,
				Load: func(context.Context) ([]fulltext.Doc, error) { return nil, none }}
			run := func() search.Result {
				return search.Search(ctx, []search.Source{source}, search.Options{Text: "premium"})
			}
			Eventually(run).Should(And(HaveField("Hits", BeEmpty()), HaveField("Sources", ConsistOf(HaveField("Skipped", ContainSubstring("no specs"))))))
			Expect(ids(source.Index, "lapsing")).To(BeEmpty())
		})

		It("keeps the records of a source that has none any more when they cannot be dropped, saying why", func() {
			saved(fulltext.Options{}, docs)
			var cancel context.CancelFunc
			source := fulltext.Source{Index: open(fulltext.Options{IndexPath: path}), SourceName: "specs", SourceKind: "rule", Scope: "dev", MaxAge: time.Hour, Wait: 10 * time.Second,
				Load: func(context.Context) ([]fulltext.Doc, error) {
					cancel()
					return nil, search.ErrUnsupported
				},
				Detach: func(ctx context.Context) (context.Context, func(), error) {
					ctx, cancel = context.WithCancel(context.WithoutCancel(ctx))
					return ctx, cancel, nil
				}}
			run := func() search.Result {
				return search.Search(ctx, []search.Source{source}, search.Options{Text: "premium"})
			}
			Eventually(func() string { return run().Sources[0].Warning }).Should(ContainSubstring("context canceled"))
			Expect(run().Hits).To(HaveLen(2))
		})

		It("does not grow with the changes made to it", func() {
			var sizes []int64
			for round := range 41 {
				changed := make([]fulltext.Doc, 200)
				for n := range changed {
					changed[n] = doc(fmt.Sprintf("D.%03d", n), "Record", strings.Repeat(fmt.Sprintf("word%d round%d ", n, (round+n)%7), 40))
				}
				saved(fulltext.Options{}, changed)
				file, err := os.Stat(path)
				Expect(err).NotTo(HaveOccurred())
				sizes = append(sizes, file.Size())
			}
			Expect(sizes[40]).To(BeNumerically("<", 2*sizes[4]), "sizes %v", sizes)
		})

		It("lets a source answer at once while it reads the records again", func() {
			saved(fulltext.Options{}, docs)
			gate, failure := make(chan struct{}), errors.New("repository unreachable")
			var fail atomic.Bool
			fail.Store(true)
			source := fulltext.Source{Index: open(fulltext.Options{IndexPath: path}), SourceName: "specs", SourceKind: "rule", Scope: "dev", MaxAge: time.Hour, Wait: 10 * time.Second,
				Load: func(context.Context) ([]fulltext.Doc, error) {
					<-gate
					if fail.Load() {
						return nil, failure
					}
					return docs[:1], nil
				}}
			run := func() search.Result {
				return search.Search(ctx, []search.Source{source}, search.Options{Text: "premium"})
			}
			Expect(run().Sources).To(Equal([]search.SourceResult{{Name: "specs", Kind: "rule", Hits: 2}}), "without waiting")
			gate <- struct{}{}
			Eventually(func() string { return run().Sources[0].Warning }).Should(ContainSubstring("repository unreachable"))
			Expect(run().Hits).To(HaveLen(2), "the ones held stand")
			fail.Store(false)
			close(gate)
			Eventually(run).Should(HaveField("Sources", Equal([]search.SourceResult{{Name: "specs", Kind: "rule", Hits: 1}})))
		})
	})

	Describe("as a search source", func() {
		var (
			source   fulltext.Source
			gate     chan struct{}
			failure  atomic.Pointer[error]
			reads    *atomic.Int32
			released *atomic.Int32
		)
		BeforeEach(func() {
			// A read can outlive its spec, so it keeps to that spec's gate and counts.
			held, counted, freed := make(chan struct{}, 10), new(atomic.Int32), new(atomic.Int32)
			gate, reads, released = held, counted, freed
			failure.Store(nil)
			source = fulltext.Source{Index: open(fulltext.Options{}), SourceName: "specs", SourceKind: "rule", Scope: "dev", MaxAge: time.Hour, Wait: 10 * time.Second,
				Load: func(ctx context.Context) ([]fulltext.Doc, error) {
					<-held
					counted.Add(1)
					if err := failure.Load(); err != nil {
						return nil, *err
					}
					return docs, ctx.Err()
				},
				Detach: func(ctx context.Context) (context.Context, func(), error) {
					return context.WithoutCancel(ctx), func() { freed.Add(1) }, nil
				}}
		})
		run := func() search.Result {
			return search.Search(ctx, []search.Source{source}, search.Options{Text: "premium"})
		}

		It("waits for its first records only, and reads them once", func() {
			gate <- struct{}{}
			Expect(run().Sources).To(Equal([]search.SourceResult{{Name: "specs", Kind: "rule", Hits: 2}}))
			Expect(run().Hits).To(HaveLen(2))
			Expect(reads.Load()).To(Equal(int32(1)))
			Eventually(released.Load).Should(Equal(int32(1)))
		})

		It("says so when the first records take longer, and finds them once read", func() {
			source.Wait = 20 * time.Millisecond
			Expect(run().Sources[0].Warning).To(ContainSubstring("still being read"))
			gate <- struct{}{}
			Eventually(func() int { return len(run().Hits) }).Should(Equal(2))
			Expect(reads.Load()).To(Equal(int32(1)))
		})

		It("searches the records held while it reads them again, and says when that failed", func() {
			gate <- struct{}{}
			Expect(run().Hits).To(HaveLen(2))
			source.MaxAge = 0
			Expect(run().Sources).To(Equal([]search.SourceResult{{Name: "specs", Kind: "rule", Hits: 2}}), "without waiting")
			unreachable := errors.New("repository unreachable")
			failure.Store(&unreachable)
			gate <- struct{}{}
			Eventually(func() string { return run().Sources[0].Warning }).Should(ContainSubstring("repository unreachable"))
			Expect(run().Hits).To(HaveLen(2))
			close(gate)
		})

		It("gives up when its search does, although another waits for the database", func() {
			close(gate)
			release, err := fulltext.HoldDatabase(source.Index)
			Expect(err).NotTo(HaveOccurred())
			search := func(ctx context.Context) chan error {
				done := make(chan error, 1)
				go func() {
					_, err := source.Search(ctx, search.Query{Text: "premium"})
					done <- err
				}()
				return done
			}
			waiting := search(ctx)
			Consistently(waiting, "50ms").ShouldNot(Receive())
			short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
			defer cancel()
			hurried := search(short)
			Eventually(hurried).Should(Receive(MatchError(context.DeadlineExceeded)))
			Expect(release()).To(Succeed())
			Eventually(waiting).Should(Receive(BeNil()))
			Expect(reads.Load()).To(Equal(int32(1)))
		})

		It("fails when its first read does, and skips a scope that has none", func() {
			close(gate)
			unreachable, none := errors.New("repository unreachable"), fmt.Errorf("no specs: %w", search.ErrUnsupported)
			failure.Store(&unreachable)
			Expect(run().Sources[0].Error).To(Equal("repository unreachable"))
			failure.Store(&none)
			Expect(run().Sources[0].Skipped).To(ContainSubstring("no specs"))
		})
	})
})
