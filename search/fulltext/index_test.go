package fulltext_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

func (m *meaning) Model(context.Context) (string, error) { return m.model, nil }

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
		)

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

	Describe("as a search source", func() {
		var (
			source   fulltext.Source
			gate     chan struct{}
			failure  atomic.Pointer[error]
			reads    atomic.Int32
			released atomic.Int32
		)
		BeforeEach(func() {
			held := make(chan struct{}, 10)
			gate = held
			failure.Store(nil)
			reads.Store(0)
			released.Store(0)
			source = fulltext.Source{Index: open(fulltext.Options{}), SourceName: "specs", SourceKind: "rule", Scope: "dev", MaxAge: time.Hour, Wait: 10 * time.Second,
				Load: func(ctx context.Context) ([]fulltext.Doc, error) {
					<-held
					reads.Add(1)
					if err := failure.Load(); err != nil {
						return nil, *err
					}
					return docs, ctx.Err()
				},
				Detach: func(ctx context.Context) (context.Context, func(), error) {
					return context.WithoutCancel(ctx), func() { released.Add(1) }, nil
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
