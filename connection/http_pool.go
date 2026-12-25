package connection

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	netHTTP "net/http"
	"runtime"
	"sync"
	"time"
	"weak"
)

// pooledTransports holds one transport per TLS setup. A transport owns its idle
// connections, so one made per request pays a handshake every time and leaves
// its connection behind. Who a request is from is in its headers, so
// connections that differ only in credentials can share one.
var pooledTransports sync.Map // [sha256.Size]byte to *netHTTP.Transport

// attachedTransports holds the copies of each attached transport, one per TLS
// setup, for as long as the attached one is in use.
var attachedTransports sync.Map // weak.Pointer[netHTTP.Transport] to *sync.Map

// setup identifies the TLS settings.
func (t TLSConfig) setup() ([sha256.Size]byte, error) {
	setup, err := json.Marshal([]any{t.InsecureSkipVerify, t.HandshakeTimeout, t.CA.ValueStatic, t.Cert.ValueStatic, t.Key.ValueStatic,
		// A certificate that is configured but resolves empty is an error, not none.
		t.CA.IsEmpty(), t.Cert.IsEmpty(), t.Key.IsEmpty()})
	if err != nil {
		return [sha256.Size]byte{}, fmt.Errorf("identify TLS setup: %w", err)
	}
	return sha256.Sum256(setup), nil
}

func (t TLSConfig) pooledTransport() (*netHTTP.Transport, error) {
	if err := t.Supported(); err != nil {
		return nil, err
	}
	key, err := t.setup()
	if err != nil {
		return nil, err
	}
	if pooled, ok := pooledTransports.Load(key); ok {
		return pooled.(*netHTTP.Transport), nil
	}
	transport := &netHTTP.Transport{IdleConnTimeout: 90 * time.Second, MaxIdleConnsPerHost: 16}
	if !t.IsEmpty() {
		if transport.TLSClientConfig, err = t.TLSClientConfig(); err != nil {
			return nil, err
		}
		transport.TLSHandshakeTimeout = t.HandshakeTimeout
	}
	pooled, _ := pooledTransports.LoadOrStore(key, transport)
	return pooled.(*netHTTP.Transport), nil
}

// over is attached with the connection's TLS settings: attached itself when that
// needs no change, or else a copy that every client with these settings shares.
func (t TLSConfig) over(attached netHTTP.RoundTripper) (netHTTP.RoundTripper, error) {
	transport, ok := attached.(*netHTTP.Transport)
	if !ok {
		return t.configure(attached)
	}
	key, err := t.setup()
	if err != nil {
		return nil, err
	}
	of := weak.Make(transport)
	copies, known := attachedTransports.Load(of)
	if known {
		if configured, ok := copies.(*sync.Map).Load(key); ok {
			return configured.(netHTTP.RoundTripper), nil
		}
	}
	configured, err := t.configure(attached)
	if err != nil || configured == attached {
		return configured, err
	}
	if !known {
		if copies, known = attachedTransports.LoadOrStore(of, &sync.Map{}); !known {
			runtime.AddCleanup(transport, func(of weak.Pointer[netHTTP.Transport]) { attachedTransports.Delete(of) }, of)
		}
	}
	shared, _ := copies.(*sync.Map).LoadOrStore(key, configured)
	return shared.(netHTTP.RoundTripper), nil
}
