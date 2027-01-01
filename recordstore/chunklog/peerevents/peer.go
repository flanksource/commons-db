package peerevents

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/flanksource/commons-db/lease/objectstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
)

const (
	dialTimeout    = 2 * time.Second
	requestTimeout = 5 * time.Second
)

// peer is the elected host at one of its endpoints.
type peer struct {
	base      string
	secret    string
	transport *http.Transport
}

// reach is the host at the first endpoint of announcement that answers as it.
func reach(ctx context.Context, announcement objectstore.Announcement) (*peer, error) {
	certificate, err := x509.ParseCertificate(announcement.Certificate)
	if err != nil {
		return nil, fmt.Errorf("the certificate in the lease: %w", err)
	}
	trusted := x509.NewCertPool()
	trusted.AddCert(certificate)
	errs := []error{errors.New("the elected host cannot be reached")}
	for _, endpoint := range announcement.Endpoints {
		p := newPeer(endpoint, announcement.Secret, trusted)
		if p == nil {
			continue
		}
		err := p.announce(ctx, []chunklog.Event{})
		if err == nil {
			return p, nil
		}
		p.close()
		errs = append(errs, fmt.Errorf("%s: %w", endpoint, err))
	}
	return nil, errors.Join(errs...)
}

// newPeer is nil for a unix socket that is not on this host. One that is there by
// the same path but another host's refuses the secret.
func newPeer(endpoint, secret string, trusted *x509.CertPool) *peer {
	dialer := &net.Dialer{Timeout: dialTimeout}
	transport := &http.Transport{ResponseHeaderTimeout: requestTimeout, DialContext: dialer.DialContext}
	if socket, ok := strings.CutPrefix(endpoint, unixScheme); ok {
		if _, err := os.Stat(socket); err != nil {
			return nil
		}
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		}
		endpoint = "http://local"
	}
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: trusted, ServerName: serverName}
	return &peer{base: endpoint, secret: secret, transport: transport}
}

func (p *peer) close() {
	if p != nil {
		p.transport.CloseIdleConnections()
	}
}

func (p *peer) request(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, p.base+path, body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+p.secret)
	// Not through http.Client: a redirect would carry the secret elsewhere.
	response, err := p.transport.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode/100 != 2 {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 512))
		return nil, errors.Join(fmt.Errorf("%s: %s", response.Status, strings.TrimSpace(string(message))), response.Body.Close())
	}
	return response, nil
}

func (p *peer) announce(ctx context.Context, events []chunklog.Event) error {
	data, err := json.Marshal(events)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	response, err := p.request(ctx, http.MethodPost, announcePath, bytes.NewReader(data))
	if err != nil {
		return err
	}
	return response.Body.Close()
}

// listen delivers the host's events to fn until the stream ends, which is an
// error, calling connected once none is missed.
func (p *peer) listen(ctx context.Context, connected func(), fn func(chunklog.Event)) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	quiet := time.AfterFunc(silence, func() { cancel(errors.New("the elected host went silent")) })
	defer quiet.Stop()
	response, err := p.request(ctx, http.MethodGet, eventsPath, nil)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	lines := bufio.NewReader(response.Body)
	for first := true; ; {
		line, err := lines.ReadString('\n')
		if err != nil {
			if cause := context.Cause(ctx); cause != nil {
				err = cause
			}
			return fmt.Errorf("event stream ended: %w", err)
		}
		quiet.Reset(silence)
		if first {
			first = false
			connected()
		}
		data, ok := strings.CutPrefix(strings.TrimSpace(line), "data: ")
		if !ok {
			continue
		}
		var event chunklog.Event
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			return fmt.Errorf("decode event: %w", err)
		}
		fn(event)
	}
}
