package chunklog_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore/chunklog"
)

// memoryStore is a Store in memory that counts what is asked of it.
type memoryStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	gets    atomic.Int64
	listed  atomic.Int64 // keys returned by List
}

func (s *memoryStore) Put(_ context.Context, key string, body io.Reader) error {
	data, err := io.ReadAll(body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[key] = data
	return err
}

func (s *memoryStore) PutIfAbsent(_ context.Context, key string, body io.Reader) (bool, error) {
	data, err := io.ReadAll(body)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.objects[key]; ok || err != nil {
		return false, err
	}
	s.objects[key] = data
	return true, nil
}

func (s *memoryStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	s.gets.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.objects[key]
	if !ok {
		return nil, fmt.Errorf("%w: %s", chunklog.ErrNotFound, key)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (s *memoryStore) List(_ context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var keys []string
	for key := range s.objects {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	s.listed.Add(int64(len(keys)))
	return keys, nil
}

func (s *memoryStore) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.objects, key)
	return nil
}

var _ = Describe("a stream committed to many times", func() {
	// CHUNKLOG_SCALE_COMMITS runs it longer, such as 100000.
	commits := 600
	if value := os.Getenv("CHUNKLOG_SCALE_COMMITS"); value != "" {
		var err error
		if commits, err = strconv.Atoi(value); err != nil {
			panic(err)
		}
	}

	It("costs a new reader the same as early on", func(ctx SpecContext) {
		now, store := newClock(), &memoryStore{objects: map[string][]byte{}}
		writer := newWriter(store, "a", now.Now, nil)
		// A pass every 30s, merged by the 10 minutes and expired after an hour.
		compactor := newCompactor(store, newLocker(), "c", now.Now, []chunklog.Tier{{}, {Window: 10 * time.Minute}},
			func(o *chunklog.CompactorOptions) { o.Expire = time.Hour })
		cost := func() (gets, listed int64) {
			gets, listed = store.gets.Load(), store.listed.Load()
			read(ctx, newReader(store), chunklog.Cursor{})
			return store.gets.Load() - gets, store.listed.Load() - listed
		}
		var earlyGets, earlyListed int64
		for commit := 1; commit <= commits; commit++ {
			appendRows(ctx, writer, commit, commit)
			Expect(writer.Flush(ctx)).To(Succeed())
			_, err := compactor.Pass(ctx)
			Expect(err).NotTo(HaveOccurred())
			now.Advance(30 * time.Second)
			// An hour is 120 commits, so by now what expires keeps up with what is added.
			if commit == 200 {
				earlyGets, earlyListed = cost()
			}
		}
		gets, listed := cost()
		GinkgoWriter.Printf("after 200 commits: %d GETs, %d keys listed; after %d: %d GETs, %d keys listed\n", earlyGets, earlyListed, commits, gets, listed)
		// Where the last window stands differs by at most its 20 commits.
		Expect(gets).To(BeNumerically("<=", earlyGets+20))
		Expect(listed).To(BeNumerically("<=", earlyListed+20))
	})
})
