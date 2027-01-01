package githublog_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/git/githubevents"
	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/githublog"
	"github.com/flanksource/commons-db/recordstore/sqlite"
)

func TestGitHubLog(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "GitHub Log Suite")
}

const account = "gh.github.com.7"

// node is one host's log over a shared store.
type node struct {
	githublog.Log
	feed      githublog.Feed
	snapshots *githublog.Snapshots
	reader    *chunklog.Reader
}

func newNode(store chunklog.Store, name string, now func() time.Time) node {
	GinkgoHelper()
	dir := GinkgoT().TempDir()
	schemas := recordstore.NewSchemas()
	Expect(githublog.Register(schemas)).To(Succeed())
	local, err := sqlite.Open(sqlite.Options{Path: filepath.Join(dir, "events.sqlite"), Schema: schemas.Kind, TTL: time.Hour, SweepInterval: time.Hour})
	Expect(err).NotTo(HaveOccurred())
	writer, err := chunklog.NewWriter(chunklog.WriterOptions{Local: local, Schema: schemas.Kind, Dir: dir, Store: store, Prefix: "events", Node: name,
		AckDelay: time.Millisecond, FlushInterval: time.Hour, FlushBytes: 1 << 20})
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(writer.Close)
	reader, err := chunklog.NewReader(chunklog.ReaderOptions{Store: store, Prefix: "events", PollInterval: 10 * time.Millisecond})
	Expect(err).NotTo(HaveOccurred())
	snapshots, err := githublog.NewSnapshots(githublog.SnapshotOptions{Store: store, Prefix: "events", Reader: reader, Now: now})
	Expect(err).NotTo(HaveOccurred())
	return node{Log: githublog.Log{Backend: writer}, feed: githublog.Feed{Reader: reader, Snapshots: snapshots}, snapshots: snapshots, reader: reader}
}

func push(id string, second int) githubevents.Event {
	GinkgoHelper()
	body := fmt.Sprintf(`{"ref":"refs/heads/b%d","before":"%s","after":"%040d","repository":{"id":9007199254740993,"full_name":"acme/rules","owner":{"id":7,"login":"acme"},"pushed_at":%d,"updated_at":"2026-01-01T00:00:00Z"}}`,
		second%5, strings.Repeat("0", 40), second+1, 1767225600+second)
	event, err := githubevents.Decode(githubevents.Delivery{ID: id, Name: "push", Host: "github.com", ReceivedAt: time.Unix(1767225600+int64(second), 0)}, []byte(body))
	Expect(err).NotTo(HaveOccurred())
	return event
}

func encode(state *githubevents.State) string {
	GinkgoHelper()
	data, err := json.Marshal(state)
	Expect(err).NotTo(HaveOccurred())
	return string(data)
}

var _ = Describe("the event log", func() {
	var (
		store *chunklog.DirStore
		now   time.Time
		a, b  node
	)
	clock := func() time.Time { return now }
	BeforeEach(func() {
		var err error
		store, err = chunklog.NewDirStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		now = time.Now()
		a, b = newNode(store, "a", clock), newNode(store, "b", clock)
	})
	// boot is the state a node starting now comes to, and how many events it read.
	boot := func(ctx context.Context, on node) (*githubevents.State, int) {
		GinkgoHelper()
		state, cursor, err := on.feed.Snapshot(ctx, account)
		Expect(err).NotTo(HaveOccurred())
		tail, stop := context.WithCancel(ctx)
		defer stop()
		read := 0
		Expect(on.feed.Tail(tail, account, cursor, func(batch githubevents.Batch) error {
			for _, event := range batch.Events {
				if _, err := state.Apply(event); err != nil {
					return err
				}
				read++
			}
			if batch.Current {
				stop()
			}
			return nil
		})).To(Succeed())
		return state, read
	}
	compactor := func(on node, tiers []chunklog.Tier) *chunklog.Compactor {
		GinkgoHelper()
		locker, err := lease.NewFile(GinkgoT().TempDir(), lease.Options{Scope: "events"})
		Expect(err).NotTo(HaveOccurred())
		out, err := chunklog.NewCompactor(context.Background(), chunklog.CompactorOptions{Store: store, Prefix: "events", Node: "c", Tiers: tiers, Expire: githublog.Expire,
			Lease: locker, LeaseKey: "compactor", Interval: githublog.Interval, Hooks: []chunklog.PassHook{on.snapshots.Hook}, Now: clock})
		Expect(err).NotTo(HaveOccurred())
		return out
	}
	pass := func(ctx context.Context, c *chunklog.Compactor) {
		GinkgoHelper()
		result, err := c.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Held).To(BeTrue())
	}

	It("gives every node what any node received", func(ctx SpecContext) {
		Expect(a.Append(ctx, account, []githubevents.Event{push("1", 1)})).To(Succeed())
		Expect(b.Append(ctx, account, []githubevents.Event{push("2", 2), push("3", 1)})).To(Succeed())
		Expect(a.Append(ctx, account, []githubevents.Event{push("1", 1)})).To(Succeed(), "a redelivery")
		Expect(a.feed.Streams(ctx)).To(Equal([]string{account}))
		first, read := boot(ctx, a)
		Expect(read).To(Equal(3))
		second, _ := boot(ctx, b)
		Expect(encode(first)).To(Equal(encode(second)))
		repository, known := first.Repository(9007199254740993)
		Expect(known).To(BeTrue())
		Expect(repository.FullName).To(Equal("acme/rules"))
	})

	It("boots from a snapshot to what replaying the whole log gives", func(ctx SpecContext) {
		compact := compactor(a, githublog.Tiers())
		var events []githubevents.Event
		for n := range 40 {
			events = append(events, push(fmt.Sprint(n), n))
			on := []node{a, b}[n%2]
			Expect(on.Append(ctx, account, events[n:])).To(Succeed())
			if n%10 == 9 {
				pass(ctx, compact)
				now = now.Add(11 * time.Minute)
			}
		}
		Expect(a.Append(ctx, account, []githubevents.Event{push("late", 50)})).To(Succeed())
		whole := githubevents.NewState()
		for _, event := range append(events, push("late", 50)) {
			_, err := whole.Apply(event)
			Expect(err).NotTo(HaveOccurred())
		}
		booted, read := boot(ctx, newNode(store, "fresh", clock))
		Expect(read).To(Equal(1))
		Expect(encode(booted)).To(Equal(encode(whole)))
		keys, err := store.List(ctx, "events/_state/")
		Expect(err).NotTo(HaveOccurred())
		Expect(keys).To(HaveLen(1))
	})

	It("keeps what events said once their payloads are dropped and they expired", func(ctx SpecContext) {
		compact := compactor(a, githublog.Tiers())
		Expect(a.Append(ctx, account, []githubevents.Event{push("1", 1)})).To(Succeed())
		pass(ctx, compact)
		for _, age := range []time.Duration{3 * time.Hour, 9 * 24 * time.Hour} {
			now = now.Add(age)
			pass(ctx, compact)
		}
		var rows []string
		Expect(a.reader.ReadCommitted(ctx, chunklog.StreamRef{Kind: githublog.Kind, Stream: account}, 0, func(row chunklog.Row) error {
			rows = append(rows, string(row.Data))
			return nil
		})).To(Succeed())
		Expect(rows).To(HaveExactElements(And(ContainSubstring(`"push"`), Not(ContainSubstring("payload")))))
		now = now.Add(40 * 24 * time.Hour)
		pass(ctx, compact)
		booted, read := boot(ctx, newNode(store, "fresh", clock))
		Expect(read).To(BeZero())
		Expect(booted.Entities).To(HaveKey("branch/9007199254740993/b1"))
	})
})
