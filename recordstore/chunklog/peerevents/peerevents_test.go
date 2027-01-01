package peerevents_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/lease/objectstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/peerevents"
)

func TestPeerEvents(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Record Store Chunklog Peer Events Suite")
}

// heard collects what a subscriber delivers.
type heard struct {
	mu     sync.Mutex
	events []chunklog.Event
}

func (h *heard) add(event chunklog.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, event)
}

func (h *heard) get() []chunklog.Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]chunklog.Event(nil), h.events...)
}

// host is one member of the exchange.
type host struct {
	server *peerevents.Server
	node   *peerevents.Node
	lease  *objectstore.Locker
}

func join(dir, name string, options peerevents.ServerOptions) *host {
	GinkgoHelper()
	if options.Listen == "" {
		options.Listen, options.Advertise = "127.0.0.1:0", []string{"127.0.0.1"}
	}
	server, err := peerevents.Listen(options)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(server.Close)
	locker, err := objectstore.New(objectstore.Dir(dir), objectstore.Options{
		ExpiringOptions: lease.ExpiringOptions{Options: lease.Options{Scope: "chunklog", RetryInterval: 20 * time.Millisecond}, TTL: 3 * time.Second},
		Announce:        server.Announcement,
	})
	Expect(err).NotTo(HaveOccurred())
	node, err := peerevents.New(peerevents.Options{Server: server, Lease: locker, Holder: name})
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(node.Close)
	return &host{server: server, node: node, lease: locker}
}

func (h *host) elected(ctx context.Context) string {
	GinkgoHelper()
	pointer, _, err := h.lease.Pointer(ctx, peerevents.DefaultKey)
	Expect(err).NotTo(HaveOccurred())
	return pointer.Holder
}

func (h *host) listen() *heard {
	GinkgoHelper()
	got, ready, done := &heard{}, make(chan struct{}), make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { done <- h.node.Subscribe(ctx, got.add, func() { close(ready) }) }()
	DeferCleanup(func() {
		cancel()
		Eventually(done, 5*time.Second).Should(Receive(BeNil()))
	})
	Eventually(ready, 10*time.Second).Should(BeClosed())
	return got
}

func changed(stream string) chunklog.Event {
	return chunklog.Event{Type: chunklog.ChunkAdded, Stream: chunklog.StreamRef{Kind: "sample", Stream: stream}, Added: []string{"logs/sample/" + stream + "/t0/x.ndjson"}}
}

var _ = Describe("hosts that share an object store", func() {
	It("hear each other's events, and go on when the elected one leaves", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		first := join(dir, "a", peerevents.ServerOptions{})
		Eventually(func() string { return first.elected(ctx) }, 5*time.Second).Should(Equal("a"))
		second, third := join(dir, "b", peerevents.ServerOptions{}), join(dir, "c", peerevents.ServerOptions{})
		atFirst, atThird := first.listen(), third.listen()

		Expect(second.node.Publish(ctx, changed("one"))).To(Succeed())
		Expect(first.node.Publish(ctx, changed("two"))).To(Succeed())
		for _, got := range []*heard{atFirst, atThird} {
			Eventually(got.get, 5*time.Second).Should(ConsistOf(changed("one"), changed("two")))
		}

		Expect(first.node.Close()).To(Succeed())
		Eventually(func() string { return second.elected(ctx) }, 10*time.Second).Should(BeElementOf("b", "c"))
		Eventually(atThird.get, 10*time.Second).Should(ContainElement(HaveField("Type", chunklog.Missed)), "what was announced in between is lost, and it says so")
		Expect(second.node.Publish(ctx, changed("three"))).To(Succeed())
		Eventually(atThird.get, 5*time.Second).Should(ContainElement(changed("three")))
	}, SpecTimeout(40*time.Second))

	It("does not make a publisher or a subscriber wait for a host that cannot be reached", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		lonely := join(dir, "a", peerevents.ServerOptions{Listen: "127.0.0.1:0", Advertise: []string{"127.0.0.1:1"}})
		Eventually(func() string { return lonely.elected(ctx) }, 5*time.Second).Should(Equal("a"))
		other := join(dir, "b", peerevents.ServerOptions{})
		start := time.Now()
		Expect(other.node.Publish(ctx, changed("one"))).To(Succeed())
		Expect(time.Since(start)).To(BeNumerically("<", time.Second))
		Expect(other.listen().get()).To(BeEmpty())
	}, SpecTimeout(40*time.Second))

	It("uses the socket of a host's own process", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		sockets, err := os.MkdirTemp("", "peer")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(os.RemoveAll, sockets)
		first := join(dir, "a", peerevents.ServerOptions{Listen: "127.0.0.1:0", Advertise: []string{"127.0.0.1:1"}, Socket: filepath.Join(sockets, "a.sock")})
		Eventually(func() string { return first.elected(ctx) }, 5*time.Second).Should(Equal("a"))
		got := join(dir, "b", peerevents.ServerOptions{}).listen()
		Expect(first.node.Publish(ctx, changed("one"))).To(Succeed())
		Eventually(got.get, 5*time.Second).Should(Equal([]chunklog.Event{changed("one")}))
	}, SpecTimeout(40*time.Second))

	It("trusts only the certificate that the lease holds", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		first := join(dir, "a", peerevents.ServerOptions{})
		Eventually(func() string { return first.elected(ctx) }, 5*time.Second).Should(Equal("a"))
		announcement := first.server.Announcement("")
		Expect(peerevents.Reach(ctx, announcement)).To(Succeed())
		announcement.Certificate = join(dir, "b", peerevents.ServerOptions{}).server.Announcement("").Certificate
		Expect(peerevents.Reach(ctx, announcement)).To(MatchError(ContainSubstring("failed to verify certificate")))
		announcement.Certificate = nil
		Expect(peerevents.Reach(ctx, announcement)).NotTo(Succeed())
	}, SpecTimeout(40*time.Second))

	It("answers nobody without the secret, and nobody while it is not elected", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		first := join(dir, "a", peerevents.ServerOptions{})
		Eventually(func() string { return first.elected(ctx) }, 5*time.Second).Should(Equal("a"))
		second := join(dir, "b", peerevents.ServerOptions{})
		post := func(h *host, secret string) int {
			GinkgoHelper()
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, h.server.Announcement("").Endpoints[0]+"/announce", strings.NewReader("[]"))
			Expect(err).NotTo(HaveOccurred())
			request.Header.Set("Authorization", "Bearer "+secret)
			certificate, err := x509.ParseCertificate(h.server.Announcement("").Certificate)
			Expect(err).NotTo(HaveOccurred())
			roots := x509.NewCertPool()
			roots.AddCert(certificate)
			client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: certificate.DNSNames[0]}}}
			response, err := client.Do(request)
			Expect(err).NotTo(HaveOccurred())
			Expect(response.Body.Close()).To(Succeed())
			return response.StatusCode
		}
		Expect(post(first, "guess")).To(Equal(http.StatusUnauthorized))
		Expect(post(first, first.server.Announcement("").Secret)).To(Equal(http.StatusNoContent))
		Expect(post(second, second.server.Announcement("").Secret)).To(Equal(http.StatusServiceUnavailable))
	}, SpecTimeout(40*time.Second))
})
