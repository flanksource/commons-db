package sqlite_test

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/benbjohnson/litestream/file"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/superfly/ltx"

	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/lease/objectstore"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
	"github.com/flanksource/commons-db/recordstore/sqlite"
)

const replicaTTL = 3 * time.Second

// unreachable is a lease store that can be cut off.
type unreachable struct {
	objectstore.Objects
	cut *atomic.Bool
}

func (o unreachable) Get(ctx context.Context, key string) ([]byte, string, error) {
	if o.cut.Load() {
		return nil, "", errors.New("no route to host")
	}
	return o.Objects.Get(ctx, key)
}

func leaseOver(objects objectstore.Objects, host string) lease.Lock {
	GinkgoHelper()
	locker, err := objectstore.New(objects, objectstore.Options{ExpiringOptions: lease.ExpiringOptions{
		Options: lease.Options{Scope: "litestream", RetryInterval: 20 * time.Millisecond}, TTL: replicaTTL,
	}})
	Expect(err).NotTo(HaveOccurred())
	return locker.Mutex("records", lease.LockOptions{Holder: host})
}

// replicaLease is host's handle on the lease the hosts sharing dir replicate under.
func replicaLease(dir, host string) lease.Lock {
	GinkgoHelper()
	return leaseOver(objectstore.Dir(dir), host)
}

// countingClient counts the files written to a replica.
type countingClient struct {
	litestream.ReplicaClient
	writes *atomic.Int64
}

func (c countingClient) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	c.writes.Add(1)
	return c.ReplicaClient.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
}

var _ = Describe("two hosts replicating one file", func() {
	var replicaDir, leaseDir string
	BeforeEach(func() {
		replicaDir, leaseDir = GinkgoT().TempDir(), GinkgoT().TempDir()
	})
	open := func(replica *sqlite.Replica, writes *atomic.Int64) (*sqlite.Backend, error) {
		replica.Client = func(name string) (litestream.ReplicaClient, error) {
			return countingClient{file.NewReplicaClient(filepath.Join(replicaDir, name)), writes}, nil
		}
		return sqlite.Open(sqlite.Options{
			Path: filepath.Join(GinkgoT().TempDir(), "records.sqlite"), Schema: recordstoretest.Schema, TTL: time.Hour, SweepInterval: time.Hour, Replica: replica,
		})
	}

	It("requires a lease", func() {
		_, err := open(&sqlite.Replica{}, &atomic.Int64{})
		Expect(err).To(MatchError(ContainSubstring("needs a lease")))
	})

	It("refuses the second while the first replicates, then restores what the first wrote", func(ctx SpecContext) {
		first, err := open(&sqlite.Replica{Lease: replicaLease(leaseDir, "host-a")}, &atomic.Int64{})
		Expect(err).NotTo(HaveOccurred())
		_, err = first.Append(ctx, "run-1", recordstoretest.Kind, recordstoretest.SampleRows(1, 5))
		Expect(err).NotTo(HaveOccurred())
		_, err = open(&sqlite.Replica{Lease: replicaLease(leaseDir, "host-b"), LeaseWait: 100 * time.Millisecond}, &atomic.Int64{})
		Expect(err).To(MatchError(ContainSubstring("host-a")))

		Expect(first.Close()).To(Succeed())
		second, err := open(&sqlite.Replica{Lease: replicaLease(leaseDir, "host-b")}, &atomic.Int64{})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(second.Close)
		seqs, _ := recordstoretest.Scanned(second, "run-1", 0)
		Expect(seqs).To(HaveLen(5))
	})

	It("stops the first when it loses the lease, before the second can have it", func(ctx SpecContext) {
		var (
			cut    atomic.Bool
			writes atomic.Int64
		)
		lost := make(chan error, 1)
		first, err := open(&sqlite.Replica{
			Lease: leaseOver(unreachable{objectstore.Dir(leaseDir), &cut}, "host-a"), Lost: func(err error) { lost <- err },
		}, &writes)
		Expect(err).NotTo(HaveOccurred())
		cut.Store(true)
		second, err := open(&sqlite.Replica{Lease: replicaLease(leaseDir, "host-b")}, &atomic.Int64{})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(second.Close)
		Expect(lost).To(Receive(MatchError(lease.ErrLost)), "host-a had stopped when host-b got the lease")

		before := writes.Load()
		_, err = first.Append(ctx, "run-1", recordstoretest.Kind, recordstoretest.SampleRows(1, 50))
		Expect(err).NotTo(HaveOccurred())
		Expect(first.Seal(ctx, "run-1")).To(Succeed())
		Expect(first.Close()).To(MatchError(lease.ErrLost))
		Expect(writes.Load()).To(Equal(before), "nothing of host-a reached the replica")
	})
})
