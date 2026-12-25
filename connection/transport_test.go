package connection

import (
	gocontext "context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	netHTTP "net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/client-go/rest"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/types"
)

type opaqueTransport struct{ netHTTP.RoundTripper }

var _ = Describe("An attached HTTP transport", func() {
	var server *httptest.Server
	var serverCA string
	var dialed atomic.Int32
	var attached *netHTTP.Transport
	var ctx dbcontext.Context

	BeforeEach(func() {
		server = httptest.NewUnstartedServer(netHTTP.HandlerFunc(func(w netHTTP.ResponseWriter, r *netHTTP.Request) {
			client := "none"
			if len(r.TLS.PeerCertificates) > 0 {
				client = r.TLS.PeerCertificates[0].Subject.CommonName
			}
			w.Header().Set("X-Client", client)
			w.Header().Set("X-Authorization", r.Header.Get("Authorization"))
			_, _ = io.WriteString(w, `{"path":"`+r.URL.Path+`","client":"`+client+`","authorization":"`+r.Header.Get("Authorization")+`"}`)
		}))
		server.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
		server.StartTLS()
		DeferCleanup(server.Close)
		serverCA = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
		dialed.Store(0)
		// Any host is this server, as with a host's own tunnel or socket.
		attached = &netHTTP.Transport{DialContext: func(ctx gocontext.Context, network, _ string) (net.Conn, error) {
			dialed.Add(1)
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		}}
		DeferCleanup(attached.CloseIdleConnections)
		ctx = dbcontext.New().WithHTTPTransport(attached)
	})

	Describe("of an HTTP connection", func() {
		get := func(ctx dbcontext.Context, conn HTTPConnection) (*netHTTP.Response, error) {
			return (&netHTTP.Client{Transport: conn.TransportContext(ctx)}).Get("https://example.com/")
		}

		It("carries the connection's CA, client certificate and credentials", func() {
			cert, key := clientCertificate("reader")
			conn := HTTPConnection{Bearer: types.EnvVar{ValueStatic: "token"}, TLS: TLSConfig{
				CA: types.EnvVar{ValueStatic: serverCA}, Cert: types.EnvVar{ValueStatic: cert}, Key: types.EnvVar{ValueStatic: key}}}

			response, err := get(ctx.Wrap(gocontext.Background()), conn)
			Expect(err).NotTo(HaveOccurred())
			defer response.Body.Close() //nolint:errcheck
			Expect(response.Header).To(And(HaveKeyWithValue("X-Client", []string{"reader"}), HaveKeyWithValue("X-Authorization", []string{"Bearer token"})))

			client, err := CreateHTTPClient(ctx, conn)
			Expect(err).NotTo(HaveOccurred())
			answer, err := client.R(ctx).Get("https://example.com/")
			Expect(err).NotTo(HaveOccurred())
			Expect(answer.Header).To(And(HaveKeyWithValue("X-Client", []string{"reader"}), HaveKeyWithValue("X-Authorization", []string{"Bearer token"})))
			Expect(dialed.Load()).To(BeEquivalentTo(2))
			Expect(attached.TLSClientConfig).To(Or(BeNil(), HaveField("RootCAs", BeNil())), "the caller's transport is not changed")
		})

		It("verifies the server, also when the connection has no CA", func() {
			_, err := get(ctx, HTTPConnection{})
			Expect(err).To(MatchError(ContainSubstring("certificate")))
			client, err := CreateHTTPClient(ctx, HTTPConnection{})
			Expect(err).NotTo(HaveOccurred())
			_, err = client.R(ctx).Get("https://example.com/")
			Expect(err).To(MatchError(ContainSubstring("certificate")))
		})

		DescribeTable("verifies the server through a transport that verifies nothing", func(settings func(cert, key string) HTTPConnection) {
			attached.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // what is tested
			conn := settings(clientCertificate("another authority"))
			_, err := get(ctx, conn)
			Expect(err).To(MatchError(ContainSubstring("certificate signed by unknown authority")))
			client, err := CreateHTTPClient(ctx, conn)
			Expect(err).NotTo(HaveOccurred())
			_, err = client.R(ctx).Get("https://example.com/")
			Expect(err).To(MatchError(ContainSubstring("certificate signed by unknown authority")))
			Expect(attached.TLSClientConfig.InsecureSkipVerify).To(BeTrue(), "the caller's transport is not changed")

			conn.TLS.InsecureSkipVerify = true
			response, err := get(ctx, conn)
			Expect(err).NotTo(HaveOccurred(), "unless the connection asks not to")
			Expect(response.Body.Close()).To(Succeed())
		},
			Entry("no TLS settings", func(string, string) HTTPConnection { return HTTPConnection{} }),
			Entry("another CA", func(ca, _ string) HTTPConnection {
				return HTTPConnection{TLS: TLSConfig{CA: types.EnvVar{ValueStatic: ca}}}
			}),
			Entry("a client certificate", func(cert, key string) HTTPConnection {
				return HTTPConnection{TLS: TLSConfig{Cert: types.EnvVar{ValueStatic: cert}, Key: types.EnvVar{ValueStatic: key}}}
			}),
			Entry("a handshake timeout", func(string, string) HTTPConnection {
				return HTTPConnection{TLS: TLSConfig{HandshakeTimeout: time.Minute}}
			}),
		)

		It("verifies the server that has the OAuth tokens, whatever the connection's own", func() {
			attached.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // what is tested
			conn := HTTPConnection{TLS: TLSConfig{InsecureSkipVerify: true}, OAuth: types.OAuth{
				ClientID: types.EnvVar{ValueStatic: "id"}, ClientSecret: types.EnvVar{ValueStatic: "secret"}, TokenURL: "https://login.example.com/token"}}
			_, err := get(ctx, conn)
			Expect(err).To(MatchError(ContainSubstring("certificate signed by unknown authority")))
		})

		It("does not inherit the attached server name or client identity", func() {
			cert, key := clientCertificate("unrelated")
			pair, err := tls.X509KeyPair([]byte(cert), []byte(key))
			Expect(err).NotTo(HaveOccurred())
			attached.TLSClientConfig = &tls.Config{ServerName: "wrong.invalid", Certificates: []tls.Certificate{pair}}
			response, err := get(ctx, HTTPConnection{TLS: TLSConfig{CA: types.EnvVar{ValueStatic: serverCA}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(response.Body.Close()).To(Succeed())
			Expect(response.Header.Get("X-Client")).To(Equal("none"))
			Expect(attached.TLSClientConfig.ServerName).To(Equal("wrong.invalid"))
		})

		It("refuses a TLS dialer even without connection settings", func() {
			attached.DialTLSContext = func(gocontext.Context, string, string) (net.Conn, error) { return nil, net.ErrClosed }
			_, err := get(ctx, HTTPConnection{})
			Expect(err).To(MatchError(ContainSubstring("dials TLS itself")))
		})

		It("keeps one network connection across requests", func() {
			client := &netHTTP.Client{Transport: HTTPConnection{TLS: TLSConfig{InsecureSkipVerify: true}}.TransportContext(ctx)}
			for range 3 {
				response, err := client.Get("https://example.com/")
				Expect(err).NotTo(HaveOccurred())
				_, _ = io.Copy(io.Discard, response.Body)
				Expect(response.Body.Close()).To(Succeed())
			}
			Expect(dialed.Load()).To(BeEquivalentTo(1))
		})

		It("shares a copy between clients with the same TLS settings, and none others", func() {
			attached.TLSClientConfig = &tls.Config{ServerName: "unrelated.invalid"}
			trusting := HTTPConnection{TLS: TLSConfig{InsecureSkipVerify: true}}
			for range 3 {
				response, err := get(ctx, trusting)
				Expect(err).NotTo(HaveOccurred())
				_, _ = io.Copy(io.Discard, response.Body)
				Expect(response.Body.Close()).To(Succeed())
			}
			Expect(dialed.Load()).To(BeEquivalentTo(1))
			_, err := get(ctx, HTTPConnection{})
			Expect(err).To(MatchError(ContainSubstring("certificate")))
			other, err := trusting.TLS.over(attached.Clone())
			Expect(err).NotTo(HaveOccurred())
			Expect(trusting.TLS.over(attached)).NotTo(BeIdenticalTo(other))
		})

		It("lets go of its copies when it is no longer used", func() {
			held := func() (count int) {
				attachedTransports.Range(func(any, any) bool { count++; return true })
				return count
			}
			before := held()
			_, err := TLSConfig{InsecureSkipVerify: true}.over(&netHTTP.Transport{})
			Expect(err).NotTo(HaveOccurred())
			Eventually(func() int { runtime.GC(); return held() }).Should(BeNumerically("<=", before))
		})

		It("closes the idle connections of its copies", func() {
			configured, err := TLSConfig{InsecureSkipVerify: true}.over(attached)
			Expect(err).NotTo(HaveOccurred())
			Expect(configured).To(HaveField("IdleConnTimeout", BeNumerically(">", 0)))
			configured, err = TLSConfig{InsecureSkipVerify: true}.over(&netHTTP.Transport{IdleConnTimeout: time.Second})
			Expect(err).NotTo(HaveOccurred())
			Expect(configured).To(HaveField("IdleConnTimeout", time.Second), "the caller's own is kept")
		})

		It("has a cache scope of its own", func() {
			other := dbcontext.New().WithHTTPTransport(attached)
			Expect(ctx.ConnectionCacheScope()).NotTo(Or(Equal(other.ConnectionCacheScope()), Equal(dbcontext.New().ConnectionCacheScope())))
			Expect(ctx.Wrap(gocontext.Background()).ConnectionCacheScope()).To(Equal(ctx.ConnectionCacheScope()))
		})

		It("must not be nil", func() {
			Expect(func() { dbcontext.New().WithHTTPTransport((*netHTTP.Transport)(nil)) }).To(Panic())
		})

		DescribeTable("is refused when it would ignore the TLS settings", func(transport netHTTP.RoundTripper, message string) {
			ctx := dbcontext.New().WithHTTPTransport(transport)
			conn := HTTPConnection{TLS: TLSConfig{InsecureSkipVerify: true}}
			_, err := get(ctx, conn)
			Expect(err).To(MatchError(ContainSubstring(message)))
			_, err = CreateHTTPClient(ctx, conn)
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
			Entry("not an *http.Transport", opaqueTransport{netHTTP.DefaultTransport}, "need an *http.Transport"),
			Entry("dials TLS itself", &netHTTP.Transport{DialTLSContext: func(gocontext.Context, string, string) (net.Conn, error) { return nil, net.ErrClosed }}, "dials TLS itself"),
		)
	})

	Describe("of a Kubernetes API client", func() {
		type answer struct{ Path, Client, Authorization string }

		It("carries the config's CA, client certificate, server name and token", func() {
			cert, key := clientCertificate("reader")
			api, err := KubernetesAPI(ctx, &rest.Config{Host: "https://cluster.invalid", BearerToken: "token", TLSClientConfig: rest.TLSClientConfig{
				CAData: []byte(serverCA), CertData: []byte(cert), KeyData: []byte(key), ServerName: "example.com"}})
			Expect(err).NotTo(HaveOccurred())
			var out answer
			Expect(api.Get(ctx, &out, "api", "v1")).To(Succeed())
			Expect(out).To(Equal(answer{Path: "/api/v1", Client: "reader", Authorization: "Bearer token"}))
			Expect(dialed.Load()).To(BeEquivalentTo(1))
		})

		It("verifies the cluster through a transport that verifies nothing, unless the config asks not to", func() {
			attached.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // what is tested
			get := func(config *rest.Config) error {
				api, err := KubernetesAPI(ctx, config)
				Expect(err).NotTo(HaveOccurred())
				var out answer
				return api.Get(ctx, &out, "version")
			}
			proxy := func(*netHTTP.Request) (*url.URL, error) { return nil, nil }
			Expect(get(&rest.Config{Host: "https://example.com", BearerToken: "token"})).To(MatchError(ContainSubstring("certificate signed by unknown authority")))
			Expect(get(&rest.Config{Host: "https://example.com", BearerToken: "token", Proxy: proxy})).To(MatchError(ContainSubstring("certificate signed by unknown authority")))
			Expect(get(&rest.Config{Host: "https://example.com", TLSClientConfig: rest.TLSClientConfig{Insecure: true}})).To(Succeed())
		})

		It("follows the config's disable-compression, on a copy", func() {
			accepted := func(config *rest.Config) string {
				config.Host = "http://example.com"
				var header string
				plain := httptest.NewServer(netHTTP.HandlerFunc(func(w netHTTP.ResponseWriter, r *netHTTP.Request) {
					header = r.Header.Get("Accept-Encoding")
					_, _ = io.WriteString(w, "{}")
				}))
				defer plain.Close()
				routed := &netHTTP.Transport{DialContext: func(ctx gocontext.Context, network, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, network, plain.Listener.Addr().String())
				}}
				api, err := KubernetesAPI(dbcontext.New().WithHTTPTransport(routed), config)
				Expect(err).NotTo(HaveOccurred())
				Expect(api.Get(ctx, &answer{}, "version")).To(Succeed())
				Expect(routed.DisableCompression).To(BeFalse())
				return header
			}
			Expect(accepted(&rest.Config{})).To(Equal("gzip"))
			Expect(accepted(&rest.Config{DisableCompression: true})).To(BeEmpty())
		})

		It("needs none", func() {
			api, err := KubernetesAPI(gocontext.Background(), &rest.Config{Host: server.URL, BearerToken: "token", TLSClientConfig: rest.TLSClientConfig{CAData: []byte(serverCA)}})
			Expect(err).NotTo(HaveOccurred())
			var out answer
			Expect(api.Get(ctx, &out, "version")).To(Succeed())
			Expect(out).To(Equal(answer{Path: "/version", Client: "none", Authorization: "Bearer token"}))
		})

		It("refuses one that would ignore the config's CA", func() {
			ctx := dbcontext.New().WithHTTPTransport(opaqueTransport{netHTTP.DefaultTransport})
			_, err := KubernetesAPI(ctx, &rest.Config{Host: server.URL, TLSClientConfig: rest.TLSClientConfig{CAData: []byte(serverCA)}})
			Expect(err).To(MatchError(ContainSubstring("need an *http.Transport")))
		})

		It("reads the ContainerCluster of Config Connector", func() {
			cluster := &CNRMConnection{ClusterResource: "prod", ClusterResourceNamespace: "infra"}
			// CNRM and GKE endpoints come without a scheme.
			obj, err := cluster.clusterResource(ctx, &rest.Config{Host: "example.com", BearerToken: "token", TLSClientConfig: rest.TLSClientConfig{CAData: []byte(serverCA)}})
			Expect(err).NotTo(HaveOccurred())
			Expect(obj.Object).To(HaveKeyWithValue("path", "/apis/container.cnrm.cloud.google.com/v1beta1/namespaces/infra/containerclusters/prod"))
		})
	})
})

// clientCertificate is a self-signed certificate and its key, in PEM.
func clientCertificate(name string) (string, string) {
	GinkgoHelper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	Expect(err).NotTo(HaveOccurred())
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	Expect(err).NotTo(HaveOccurred())
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	Expect(err).NotTo(HaveOccurred())
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))
}
