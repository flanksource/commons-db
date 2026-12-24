package inspect_test

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	inspection "github.com/flanksource/commons-db/inspect"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a cache that keeps values by what they cost", func() {
	const key = "values"
	var clock *fakeClock
	var memo *inspection.Memo[string]
	var loads atomic.Int32
	var timeouts chan time.Duration

	// load answers after took on the clock, noting how long it was given.
	load := func(took time.Duration) func(context.Context) (string, error) {
		return func(ctx context.Context) (string, error) {
			deadline, _ := ctx.Deadline()
			timeouts <- time.Until(deadline).Round(time.Second)
			loads.Add(1)
			clock.Advance(took)
			return "v", nil
		}
	}
	get := func(ctx context.Context, took time.Duration) inspection.CacheMetadata {
		result, err := memo.Get(ctx, inspection.GetOptions[string]{Key: key, Load: load(took)})
		ExpectWithOffset(1, err).NotTo(HaveOccurred())
		return result.Cache
	}

	BeforeEach(func() {
		clock = &fakeClock{now: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)}
		loads.Store(0)
		timeouts = make(chan time.Duration, 10)
		memo = inspection.NewMemo(memoOptions(clock, inspection.Policy(inspection.CacheClassTraceValues)))
	})

	DescribeTable("keeps a value fresh for sixty times its load, within bounds", func(ctx SpecContext, took, fresh time.Duration) {
		cache := get(ctx, took)
		Expect(cache.FreshUntil.Sub(cache.LoadedAt)).To(Equal(fresh))
	},
		Entry("a quick one", 100*time.Millisecond, 30*time.Second),
		Entry("a slow one", 10*time.Second, 10*time.Minute),
		Entry("a very slow one", time.Hour, 30*time.Minute),
	)

	It("gives a refresh four times the last load, within bounds", func(ctx SpecContext) {
		for _, step := range []struct{ took, given time.Duration }{{5 * time.Second, 30 * time.Second}, {time.Second, 20 * time.Second}, {time.Minute, 10 * time.Second}, {time.Second, time.Minute}} {
			_, err := memo.Get(ctx, inspection.GetOptions[string]{Key: key, Refresh: true, Load: load(step.took)})
			Expect(err).NotTo(HaveOccurred())
			Expect(<-timeouts).To(Equal(step.given))
		}
	})

	It("keeps the cost of the newest load when an older one fails after it", func(ctx SpecContext) {
		get(ctx, time.Second)
		clock.Advance(2 * time.Minute)
		release := make(chan struct{})
		stale, err := memo.Get(ctx, inspection.GetOptions[string]{Key: key, Load: func(context.Context) (string, error) {
			<-release
			return "", errors.New("busy")
		}})
		Expect(err).NotTo(HaveOccurred())
		Expect(stale.Cache.Refreshing).To(BeTrue())
		_, err = memo.Get(ctx, inspection.GetOptions[string]{Key: key, Refresh: true, Load: load(2 * time.Second)})
		Expect(err).NotTo(HaveOccurred())
		clock.Advance(20 * time.Second)
		close(release)
		Eventually(func() int { return memo.Stats().Filling }).Should(BeZero())
		Expect(get(ctx, 0).LoadMS).To(Equal(int64(2000)))
	})

	It("waits before it loads a value too old to serve again, once a load failed", func(ctx SpecContext) {
		get(ctx, time.Second)
		clock.Advance(3 * time.Hour)
		busy, attempts := errors.New("busy"), 0
		fail := func() error {
			_, err := memo.Get(ctx, inspection.GetOptions[string]{Key: key, Load: func(context.Context) (string, error) {
				attempts++
				return "", busy
			}})
			return err
		}
		Expect(fail()).To(MatchError(busy))
		Expect(fail()).To(MatchError(busy))
		Expect(attempts).To(Equal(1))
		clock.Advance(5 * time.Minute)
		Expect(get(ctx, 0).State).To(Equal(inspection.CacheStateFresh))
	})

	It("serves a stale value while it reloads, but makes the reader of a much older one wait", func(ctx SpecContext) {
		get(ctx, time.Second)
		clock.Advance(2 * time.Minute)
		stale := get(ctx, 0)
		Expect(stale.State).To(Equal(inspection.CacheStateStale))
		Expect(stale.LoadMS).To(Equal(int64(1000)))
		Eventually(loads.Load).Should(Equal(int32(2)))
		Eventually(func() inspection.CacheState { return get(ctx, 0).State }).Should(Equal(inspection.CacheStateFresh))

		clock.Advance(3 * time.Hour)
		waited := get(ctx, 0)
		Expect(waited.State).To(Equal(inspection.CacheStateFresh))
		Expect(waited.Cached).To(BeFalse())
	})
})
