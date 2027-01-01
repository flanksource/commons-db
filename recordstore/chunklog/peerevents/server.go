package peerevents

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/lease/objectstore"
	"github.com/flanksource/commons-db/localowner"
	"github.com/flanksource/commons-db/recordstore/chunklog"
)

const (
	announcePath = "/announce"
	eventsPath   = "/events"
	unixScheme   = "unix://"

	maxAnnounced     = 256
	maxAnnouncedSize = 4 << 20

	// beatEvery is how often an idle stream says that it is alive, and silence how
	// long a listener waits for that.
	beatEvery = 5 * time.Second
	silence   = 3 * beatEvery
)

// ServerOptions configure a Server.
type ServerOptions struct {
	// Listen is the TCP address to serve HTTPS on, such as ":8443"; empty is a
	// free port of every interface.
	Listen string
	// Advertise are the hosts, or host:port pairs, other hosts reach it at. Empty
	// is every address of this host but loopback ones.
	Advertise []string
	// Socket is the path of a unix socket to serve this host's processes on too;
	// empty serves none.
	Socket string
}

// Server is where a host listens for the others, all the time but answering only
// while it is elected. Callers prove that they can read the object store with a
// secret only the lease tells, and know the server by its certificate there.
type Server struct {
	announcement objectstore.Announcement
	http         *http.Server
	secret       string
	bus          *chunklog.Bus

	mu sync.Mutex
	// serving is not nil while this host is elected, and its end closes the
	// streams of the listeners.
	serving context.Context
	end     context.CancelFunc

	running sync.WaitGroup
}

// Elected says whether this host is the elected one, for other work that one host
// should do.
func (s *Server) Elected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.serving != nil
}

// Listen starts a server with a certificate and a secret of its own.
func Listen(options ServerOptions) (*Server, error) {
	certificate, err := newCertificate()
	if err != nil {
		return nil, fmt.Errorf("peerevents: create certificate: %w", err)
	}
	listen := options.Listen
	if listen == "" {
		listen = ":0"
	}
	plain, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, fmt.Errorf("peerevents: %w", err)
	}
	s := &Server{secret: rand.Text(), bus: chunklog.NewBus()}
	s.announcement = objectstore.Announcement{Certificate: certificate.Certificate[0], Secret: s.secret}
	listeners := []net.Listener{tls.NewListener(plain, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS13})}
	if options.Socket != "" {
		local, err := localowner.Listen(options.Socket)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("peerevents: %w", err), plain.Close())
		}
		listeners = append(listeners, local)
		s.announcement.Endpoints = append(s.announcement.Endpoints, unixScheme+options.Socket)
	}
	endpoints, err := advertised(options.Advertise, plain.Addr().(*net.TCPAddr).Port)
	if err != nil {
		for _, listener := range listeners {
			err = errors.Join(err, listener.Close())
		}
		return nil, err
	}
	s.announcement.Endpoints = append(s.announcement.Endpoints, endpoints...)
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+announcePath, s.guard(s.announced))
	mux.HandleFunc("GET "+eventsPath, s.guard(s.stream))
	s.http = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	for _, listener := range listeners {
		s.running.Go(func() {
			if err := s.http.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
				logger.Errorf("peerevents: serve %s: %v", listener.Addr(), err)
			}
		})
	}
	return s, nil
}

// Announcement is how to reach the server: what a lease publishes, as its
// objectstore.Options.Announce.
func (s *Server) Announcement(string) objectstore.Announcement { return s.announcement }

// Close stops listening.
func (s *Server) Close() error {
	s.retire()
	err := s.http.Close()
	s.running.Wait()
	return err
}

func (s *Server) serve() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.serving, s.end = context.WithCancel(context.Background())
}

func (s *Server) retire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.end != nil {
		s.end()
	}
	s.serving, s.end = nil, nil
}

// guard answers only callers that have the secret, and only while elected.
func (s *Server) guard(next func(context.Context, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	want := []byte("Bearer " + s.secret)
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		s.mu.Lock()
		serving := s.serving
		s.mu.Unlock()
		if serving == nil {
			http.Error(w, "this host is not elected", http.StatusServiceUnavailable)
			return
		}
		next(serving, w, r)
	}
}

func (s *Server) announced(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	var events []chunklog.Event
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAnnouncedSize)).Decode(&events); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for _, event := range events {
		// A bus drops what a listener is too slow for, and never fails.
		_ = s.bus.Publish(ctx, event)
	}
	w.WriteHeader(http.StatusNoContent)
}

// stream sends events as server-sent events until the listener leaves or this
// host is no longer elected. Its first line says that no later event is missed.
func (s *Server) stream(serving context.Context, w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(serving, cancel)()
	flush := http.NewResponseController(w).Flush
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	events := make(chan chunklog.Event, maxAnnounced)
	registered := make(chan struct{})
	subscribed := make(chan struct{})
	go func() {
		defer close(subscribed)
		_ = s.bus.Subscribe(ctx, func(event chunklog.Event) {
			select {
			case events <- event:
			case <-ctx.Done():
			}
		}, func() { close(registered) })
	}()
	defer func() {
		cancel()
		<-subscribed
	}()
	<-registered
	ticker := time.NewTicker(beatEvery)
	defer ticker.Stop()
	line := ": listening\n\n"
	for {
		if _, err := w.Write([]byte(line)); err != nil {
			return
		}
		if err := flush(); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			line = ": alive\n\n"
		case event := <-events:
			data, err := json.Marshal(event)
			if err != nil {
				logger.Errorf("peerevents: encode %s event: %v", event.Type, err)
				return
			}
			line = "data: " + string(data) + "\n\n"
		}
	}
}

// advertised is the URLs of hosts, at port where one names none.
func advertised(hosts []string, port int) ([]string, error) {
	if len(hosts) == 0 {
		addresses, err := net.InterfaceAddrs()
		if err != nil {
			return nil, fmt.Errorf("peerevents: list this host's addresses: %w", err)
		}
		for _, address := range addresses {
			if network, ok := address.(*net.IPNet); ok && network.IP.IsGlobalUnicast() {
				hosts = append(hosts, network.IP.String())
			}
		}
	}
	if len(hosts) == 0 {
		return nil, errors.New("peerevents: this host has no address to advertise")
	}
	urls := make([]string, len(hosts))
	for index, host := range hosts {
		if _, _, err := net.SplitHostPort(host); err != nil {
			host = net.JoinHostPort(host, strconv.Itoa(port))
		}
		urls[index] = "https://" + host
	}
	return urls, nil
}

// serverName is what every certificate is for, as hosts have no name in common
// with their endpoints.
const serverName = "chunklog-peer"

// newCertificate is a certificate no authority signed: callers trust it because
// the lease holds it. It is valid for long enough that no host's clock matters.
func newCertificate() (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return tls.Certificate{}, err
	}
	host, err := os.Hostname()
	if err != nil {
		return tls.Certificate{}, err
	}
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: host}, DNSNames: []string{serverName},
		NotBefore: time.Now().AddDate(-10, 0, 0), NotAfter: time.Now().AddDate(10, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, err
}
