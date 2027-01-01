package pollevents_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/pollevents"
)

func TestPollEvents(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Record Store Chunklog Poll Events Suite")
}

const (
	prefix = "logs"
	run    = "logs/sample/run-1/"
)

var ref = chunklog.StreamRef{Kind: "sample", Stream: "run-1"}

// events collects what a subscriber delivers.
type events struct {
	mu   sync.Mutex
	list []chunklog.Event
}

func (e *events) add(event chunklog.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, event)
}

func (e *events) get() []chunklog.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]chunklog.Event(nil), e.list...)
}

func put(ctx context.Context, store chunklog.Store, key, body string) {
	GinkgoHelper()
	Expect(store.Put(ctx, key, strings.NewReader(body))).To(Succeed())
}

var _ = Describe("polling a store for events", func() {
	var (
		store    *chunklog.DirStore
		received *events
		done     chan error
		cancel   context.CancelFunc
	)

	BeforeEach(func(ctx SpecContext) {
		var err error
		store, err = chunklog.NewDirStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		put(ctx, store, run+"t0/baseline.ndjson", "")

		subscriber, err := pollevents.New(pollevents.Options{Store: store, Prefix: prefix, Interval: 10 * time.Millisecond})
		Expect(err).NotTo(HaveOccurred())
		received, done = &events{}, make(chan error, 1)
		var subscribeCtx context.Context
		subscribeCtx, cancel = context.WithCancel(context.Background())
		DeferCleanup(cancel)
		ready := make(chan struct{})
		go func() { done <- subscriber.Subscribe(subscribeCtx, received.add, func() { close(ready) }) }()
		Eventually(ready).Should(BeClosed())
		Consistently(received.get, 50*time.Millisecond).Should(BeEmpty())
	})

	It("announces new interim chunks and commits, then removed keys, and returns on cancel", func(ctx SpecContext) {
		chunk := run + "t1/0000000000000000001-0000000000000000002-00000000000000000001-node-a.ndjson.zst"
		head, err := json.Marshal(chunklog.StreamHead{N: 1, LastGseq: 2, Nodes: map[string]chunklog.NodeMark{"node-a": {Seq: 2, Gseq: 2}}, Chunks: []chunklog.Chunk{{Tier: 1, Key: chunk, FirstGseq: 1, LastGseq: 2}}})
		Expect(err).NotTo(HaveOccurred())
		put(ctx, store, run+"t0/added.ndjson", "")
		put(ctx, store, chunk, "")
		Consistently(received.get, 50*time.Millisecond).ShouldNot(ContainElement(HaveField("Type", chunklog.Compacted)))
		put(ctx, store, run+"head/0000000000000000001.json", string(head))

		Eventually(received.get).Should(ConsistOf(
			chunklog.Event{Type: chunklog.ChunkAdded, Stream: ref, Added: []string{run + "t0/added.ndjson"}},
			chunklog.Event{Type: chunklog.Compacted, Stream: ref, Tier: 1, Added: []string{chunk}, LastGseq: 2, Nodes: map[string]int64{"node-a": 2}},
		))

		Expect(store.Delete(ctx, run+"t0/baseline.ndjson")).To(Succeed())
		Expect(store.Delete(ctx, run+"t0/added.ndjson")).To(Succeed())
		Eventually(received.get).Should(ContainElement(
			chunklog.Event{Type: chunklog.Compacted, Stream: ref, Removed: []string{run + "t0/added.ndjson", run + "t0/baseline.ndjson"}},
		))

		cancel()
		Eventually(done).Should(Receive(BeNil()))
	})
})

var _ = Describe("a poll subscriber's options", func() {
	It("requires a store and a positive interval", func() {
		_, err := pollevents.New(pollevents.Options{Prefix: prefix, Interval: time.Second})
		Expect(err).To(MatchError(ContainSubstring("store")))
		store, err := chunklog.NewDirStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		_, err = pollevents.New(pollevents.Options{Store: store, Prefix: prefix})
		Expect(err).To(MatchError(ContainSubstring("interval")))
	})
})
