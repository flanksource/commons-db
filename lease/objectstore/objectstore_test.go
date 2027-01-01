package objectstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
	"github.com/flanksource/commons-db/cloud/aws/s3test"
	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/lease/leasetest"
	"github.com/flanksource/commons-db/lease/objectstore"
)

func TestObjectStoreLease(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Object Store Lease Suite")
}

func s3Objects(server *s3test.Server) objectstore.Objects {
	GinkgoHelper()
	session, err := server.Session()
	Expect(err).NotTo(HaveOccurred())
	return objectstore.S3(session.S3(cloudaws.S3Options{PathStyle: true}), s3test.Bucket)
}

// shared is a factory whose lockers of one scope share what open returns.
func shared(open func() objectstore.Objects) leasetest.Factory {
	stores := map[string]objectstore.Objects{}
	return func(options lease.ExpiringOptions) (lease.Locker, error) {
		if stores[options.Scope] == nil {
			stores[options.Scope] = open()
		}
		locker, err := objectstore.New(stores[options.Scope], objectstore.Options{ExpiringOptions: options, Prefix: "logs"})
		if err != nil {
			return nil, err
		}
		return locker.Backend, nil
	}
}

var _ = Describe("lease backends", func() {
	overS3 := shared(func() objectstore.Objects {
		server := s3test.New(s3test.Options{})
		DeferCleanup(server.Close)
		return s3Objects(server)
	})
	overDir := shared(func() objectstore.Objects { return objectstore.Dir(GinkgoT().TempDir()) })
	for name, factory := range map[string]leasetest.Factory{"S3": overS3, "Directory": overDir} {
		leasetest.LockerContract(name, leasetest.Capabilities{MutexOnly: true}, factory)
		leasetest.HoldersContract(name, leasetest.HolderBackend{Factory: factory, Lose: leasetest.ExpireUnrenewed, MutexOnly: true})
	}
})

// partitioned fails every request while it is cut off.
type partitioned struct {
	objectstore.Objects
	cut atomic.Bool
}

func (p *partitioned) Get(ctx context.Context, key string) ([]byte, string, error) {
	if p.cut.Load() {
		return nil, "", errors.New("no route to host")
	}
	return p.Objects.Get(ctx, key)
}

func (p *partitioned) Swap(ctx context.Context, key string, data []byte, version string) error {
	if p.cut.Load() {
		return errors.New("no route to host")
	}
	return p.Objects.Swap(ctx, key, data, version)
}

var _ = Describe("an object store lease", func() {
	const key = "compactor"
	var (
		lose    atomic.Int32
		server  *s3test.Server
		objects objectstore.Objects
	)
	BeforeEach(func() {
		lose.Store(0)
		server = s3test.New(s3test.Options{Fault: func(r s3test.Request) s3test.Fault {
			if r.Operation == s3test.Put && lose.Add(-1) >= 0 {
				return s3test.LoseReply
			}
			return s3test.None
		}})
		DeferCleanup(server.Close)
		objects = s3Objects(server)
	})
	open := func(objects objectstore.Objects, announce func(string) objectstore.Announcement) *objectstore.Locker {
		GinkgoHelper()
		locker, err := objectstore.New(objects, objectstore.Options{
			ExpiringOptions: lease.ExpiringOptions{Options: lease.Options{Scope: "chunklog", RetryInterval: 20 * time.Millisecond}, TTL: leasetest.ContractTTL},
			Prefix:          "logs", Announce: announce,
		})
		Expect(err).NotTo(HaveOccurred())
		return locker
	}

	It("knows its own write when the reply is lost", func(ctx SpecContext) {
		lose.Store(1)
		held, acquired, err := open(objects, nil).Mutex(key, leasetest.As("a")).TryLock(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(acquired).To(BeTrue())
		lose.Store(1)
		Expect(held.Unlock(ctx)).To(Succeed())
		_, found, err := open(objects, nil).Pointer(ctx, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeFalse())
	})

	It("tells others how to reach its holder, and stops when it is released", func(ctx SpecContext) {
		announced := objectstore.Announcement{Endpoints: []string{"https://10.0.0.7:8443"}, Certificate: []byte("certificate"), Secret: "s3cret"}
		held := leasetest.Hold(ctx, open(objects, func(string) objectstore.Announcement { return announced }).Mutex(key, leasetest.As("a")))
		pointer, found, err := open(objects, nil).Pointer(ctx, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(pointer).To(And(HaveField("Epoch", int64(1)), HaveField("Holder", "a"), HaveField("Announcement", announced)))

		Expect(held.Unlock(ctx)).To(Succeed())
		data, _, err := objects.Get(ctx, "logs/_owner/chunklog/compactor.json")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("s3cret"))
		leasetest.Hold(ctx, open(objects, nil).Mutex(key, leasetest.As("b")))
		pointer, _, err = open(objects, nil).Pointer(ctx, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(pointer).To(And(HaveField("Epoch", int64(2)), HaveField("Holder", "b")))
	})

	It("is given up by a holder cut off from the store before another can take it", func(ctx SpecContext) {
		link := &partitioned{Objects: objects}
		held := leasetest.Hold(ctx, open(link, nil).Mutex(key, leasetest.As("cut")))
		waiting := open(objects, nil).Mutex(key, leasetest.As("rival")).LockWait(ctx)
		link.cut.Store(true)
		var result lease.Result
		Eventually(waiting, 4*leasetest.ContractTTL).Should(Receive(&result))
		Expect(result.Err).NotTo(HaveOccurred())
		DeferCleanup(result.Lease.Unlock, context.Background())
		Expect(held.Done()).To(BeClosed(), "the cut-off holder knew first")
		Expect(held.Err()).To(MatchError(lease.ErrLost))

		link.cut.Store(false)
		Expect(held.Unlock(ctx)).To(Succeed())
		pointer, found, err := open(objects, nil).Pointer(ctx, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue(), "the old holder's release does not touch the new lease")
		Expect(pointer).To(And(HaveField("Epoch", int64(2)), HaveField("Holder", "rival")))
	})

	DescribeTable("expires by how long it is unchanged, whatever its holder's clock said", func(ctx SpecContext, skew time.Duration) {
		data, err := json.Marshal(map[string]any{"epoch": 7, "revision": 3, "token": "gone", "holder": "dead", "since": time.Now().Add(skew), "ttlSeconds": 3})
		Expect(err).NotTo(HaveOccurred())
		Expect(objects.Create(ctx, "logs/_owner/chunklog/compactor.json", data)).To(Succeed())
		locker := open(objects, nil)
		start := time.Now()
		leasetest.ExpectBusy(locker.Mutex(key, leasetest.As("b")).TryLock(ctx))
		leasetest.Hold(ctx, locker.Mutex(key, leasetest.As("b")))
		Expect(time.Since(start)).To(BeNumerically("~", leasetest.ContractTTL, time.Second))
		pointer, _, err := locker.Pointer(ctx, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(pointer.Epoch).To(Equal(int64(8)))
	}, Entry("an hour ahead", time.Hour), Entry("an hour behind", -time.Hour))

	It("refuses an object that is not a lease instead of overwriting it", func(ctx SpecContext) {
		Expect(objects.Create(ctx, "logs/_owner/chunklog/compactor.json", []byte(`{"some":"config"}`))).To(Succeed())
		_, _, err := open(objects, nil).Mutex(key, leasetest.As("a")).TryLock(ctx)
		Expect(err).To(MatchError(ContainSubstring("not a lease record")))
		Expect(strings.Join(server.Keys(), " ")).To(Equal("logs/_owner/chunklog/compactor.json"))
	})
})
