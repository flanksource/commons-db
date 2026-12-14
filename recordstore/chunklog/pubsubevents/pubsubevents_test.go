package pubsubevents_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gocloud.dev/pubsub"
	_ "gocloud.dev/pubsub/mempubsub"

	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/pubsubevents"
)

func TestPubSubEvents(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Record Store Chunklog Pub/Sub Events Suite")
}

// ackDeadline is short so an unacked message would be redelivered within a spec.
const ackDeadline = 50 * time.Millisecond

var event = chunklog.Event{
	Type: chunklog.Compacted, Stream: chunklog.StreamRef{Kind: "sample", Stream: "run-1"}, Tier: 1,
	Added: []string{"logs/sample/run-1/t1/a.ndjson.zst"}, Removed: []string{"logs/sample/run-1/t0/a.ndjson"},
	LastGseq: 7, Nodes: map[string]int64{"node-a": 3},
}

type received struct {
	mu     sync.Mutex
	events []chunklog.Event
}

func (r *received) add(event chunklog.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *received) get() []chunklog.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]chunklog.Event(nil), r.events...)
}

var _ = Describe("events over a pub/sub topic", func() {
	var (
		url       string
		publisher *pubsubevents.Publisher
		got       *received
		done      chan error
		invalid   chan error
		cancel    context.CancelFunc
	)

	BeforeEach(func(ctx SpecContext) {
		url = fmt.Sprintf("mem://chunklog-events-%d", time.Now().UnixNano())
		var err error
		publisher, err = pubsubevents.OpenPublisher(ctx, url)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(publisher.Close)
		invalid = make(chan error, 1)
		subscriber, err := pubsubevents.OpenSubscriber(ctx, fmt.Sprintf("%s?ackdeadline=%s", url, ackDeadline), func(err error) { invalid <- err })
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(subscriber.Close)

		got, done = &received{}, make(chan error, 1)
		var subscribeCtx context.Context
		subscribeCtx, cancel = context.WithCancel(context.Background())
		DeferCleanup(cancel)
		go func() { done <- subscriber.Subscribe(subscribeCtx, got.add, func() {}) }()
	})

	It("delivers each published event decoded, acked once, and returns nil on cancel", func(ctx SpecContext) {
		Expect(publisher.Publish(ctx, event)).To(Succeed())
		Eventually(got.get).Should(Equal([]chunklog.Event{event}))
		// an unacked message would come back after the ack deadline
		Consistently(got.get, 6*ackDeadline).Should(HaveLen(1))

		cancel()
		Eventually(done).Should(Receive(BeNil()))
	})

	It("reports and acknowledges malformed JSON and continues delivering", func(ctx SpecContext) {
		topic, err := pubsub.OpenTopic(ctx, url)
		Expect(err).NotTo(HaveOccurred())
		Expect(topic.Send(ctx, &pubsub.Message{Body: []byte("not json")})).To(Succeed())
		Eventually(invalid).Should(Receive(MatchError(ContainSubstring("decode"))))
		Expect(publisher.Publish(ctx, event)).To(Succeed())
		Eventually(got.get).Should(Equal([]chunklog.Event{event}))
		Consistently(invalid, 6*ackDeadline).ShouldNot(Receive())
		cancel()
		Eventually(done).Should(Receive(BeNil()))
	})
})
