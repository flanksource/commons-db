package connection

import (
	"io"
	"net"
	netHTTP "net/http"
	"net/http/httptest"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("HTTPConnection.Transport", func() {
	var opened atomic.Int32
	var server *httptest.Server

	BeforeEach(func() {
		opened.Store(0)
		server = httptest.NewUnstartedServer(netHTTP.HandlerFunc(func(w netHTTP.ResponseWriter, r *netHTTP.Request) {
			user, _, _ := r.BasicAuth()
			_, _ = io.WriteString(w, user)
		}))
		server.Config.ConnState = func(_ net.Conn, state netHTTP.ConnState) {
			if state == netHTTP.StateNew {
				opened.Add(1)
			}
		}
		server.StartTLS()
		DeferCleanup(server.Close)
	})

	get := func(tls TLSConfig, user string) (string, error) {
		connection := HTTPConnection{TLS: tls}
		connection.Username.ValueStatic, connection.Password.ValueStatic = user, "example"
		response, err := (&netHTTP.Client{Transport: connection.Transport()}).Get(server.URL)
		if err != nil {
			return "", err
		}
		defer response.Body.Close() //nolint:errcheck
		body, err := io.ReadAll(response.Body)
		return string(body), err
	}

	It("keeps one network connection across requests, each sent as its own user", func() {
		trusting := TLSConfig{InsecureSkipVerify: true, HandshakeTimeout: 5 * time.Second}
		for _, user := range []string{"ann", "ann", "ben"} {
			Expect(get(trusting, user)).To(Equal(user))
		}
		Expect(opened.Load()).To(Equal(int32(1)))
	})

	It("never reuses it for a connection that verifies the server", func() {
		Expect(get(TLSConfig{InsecureSkipVerify: true}, "ann")).To(Equal("ann"))
		_, err := get(TLSConfig{}, "ann")
		Expect(err).To(MatchError(ContainSubstring("certificate")))
	})
})
