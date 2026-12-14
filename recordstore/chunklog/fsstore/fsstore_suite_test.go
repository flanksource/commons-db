package fsstore_test

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore/chunklog"
)

func TestFSStore(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Record Store Chunklog FS Store Suite")
}

// fencing is how far a variant's PutIfAbsent can be shown to fence here.
type fencing int

const (
	// noFencing: the variant refuses PutIfAbsent.
	noFencing fencing = iota
	// atomicFencing: racing writers create a key exactly once.
	atomicFencing
	// sequentialFencing: the server refuses an existing key but is not
	// atomic under a race (s3mock); the real service is.
	sequentialFencing
	// untestedFencing: the server ignores the condition (fake-gcs-server
	// ignores ifGenerationMatch); only the real service can show it.
	untestedFencing
)

// storeBehaviour is the chunklog.Store contract every variant is held to.
// newStore returns the store and a root ("" or ending in "/") that keeps each
// spec's keys apart in a shared bucket.
func storeBehaviour(newStore func() (chunklog.Store, string), fences fencing) {
	switch fences {
	case atomicFencing:
		It("lets exactly one of 8 racing writers create a key", func(ctx SpecContext) {
			store, root := newStore()
			key := root + "fence/0001.manifest.json"
			created := racePutIfAbsent(ctx, store, key, 8)
			Expect(created).To(HaveLen(1))
			Expect(get(ctx, store, key)).To(Equal(fmt.Sprint(created[0])))
		})
	case sequentialFencing, untestedFencing:
		It("creates a key once and refuses to overwrite it", func(ctx SpecContext) {
			if fences == untestedFencing {
				Skip("this emulator ignores the create-if-absent condition")
			}
			store, root := newStore()
			key := root + "fence/0001.manifest.json"
			Expect(store.PutIfAbsent(ctx, key, strings.NewReader("first"))).To(BeTrue())
			Expect(store.PutIfAbsent(ctx, key, strings.NewReader("second"))).To(BeFalse())
			Expect(get(ctx, store, key)).To(Equal("first"))
		})
	default:
		It("refuses PutIfAbsent with ErrConditionalUnsupported and writes nothing", func(ctx SpecContext) {
			store, root := newStore()
			_, err := store.PutIfAbsent(ctx, root+"fence/0001.manifest.json", strings.NewReader("x"))
			Expect(err).To(MatchError(chunklog.ErrConditionalUnsupported))
			Expect(store.List(ctx, root+"fence/")).To(BeEmpty())
		})
	}

	It("reports a missing key as ErrNotFound", func(ctx SpecContext) {
		store, root := newStore()
		_, err := store.Get(ctx, root+"logs/sample/run-1/t0/missing.ndjson")
		Expect(err).To(MatchError(chunklog.ErrNotFound))
	})

	It("lists every key under a prefix recursively and sorted, and deletes idempotently", func(ctx SpecContext) {
		store, root := newStore()
		under := func(keys ...string) []string {
			out := make([]string, len(keys))
			for index, key := range keys {
				out[index] = root + key
			}
			return out
		}
		keys := under("logs/sample/run-2/t1/b.ndjson.zst", "logs/sample/run-1/t0/b.ndjson", "logs/sample/run-1/t0/a.ndjson", "logs/other/run-1/t0/a.ndjson", "logsx/sample/run-1/t0/a.ndjson")
		for _, key := range keys {
			Expect(store.Put(ctx, key, strings.NewReader(key))).To(Succeed())
		}
		Expect(get(ctx, store, keys[0])).To(Equal(keys[0]))
		Expect(store.List(ctx, root+"logs/sample/")).To(Equal(under("logs/sample/run-1/t0/a.ndjson", "logs/sample/run-1/t0/b.ndjson", "logs/sample/run-2/t1/b.ndjson.zst")))
		Expect(store.List(ctx, root+"logs/sample/run-1/t")).To(Equal(under("logs/sample/run-1/t0/a.ndjson", "logs/sample/run-1/t0/b.ndjson")))
		Expect(store.List(ctx, root+"logs/absent/")).To(BeEmpty())

		Expect(store.Delete(ctx, keys[1])).To(Succeed())
		Expect(store.Delete(ctx, keys[1])).To(Succeed())
		Expect(store.List(ctx, root+"logs/sample/run-1/")).To(Equal(under("logs/sample/run-1/t0/a.ndjson")))
	})
}

// racePutIfAbsent runs writers concurrent PutIfAbsent calls on key and returns
// the writers that reported creating it.
func racePutIfAbsent(ctx SpecContext, store chunklog.Store, key string, writers int) []int {
	GinkgoHelper()
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		created []int
	)
	for n := range writers {
		wg.Go(func() {
			defer GinkgoRecover()
			ok, err := store.PutIfAbsent(ctx, key, strings.NewReader(fmt.Sprint(n)))
			Expect(err).NotTo(HaveOccurred())
			if ok {
				mu.Lock()
				created = append(created, n)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return created
}

func get(ctx SpecContext, store chunklog.Store, key string) string {
	GinkgoHelper()
	body, err := store.Get(ctx, key)
	Expect(err).NotTo(HaveOccurred())
	data, err := io.ReadAll(body)
	Expect(err).NotTo(HaveOccurred())
	Expect(body.Close()).To(Succeed())
	return string(data)
}
