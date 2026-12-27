package connection

import (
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
var pooledTransports sync.Map // tlsSetup to *netHTTP.Transport

// attachedTransports holds the copies of each attached transport, one per TLS
// setup, for as long as the attached one is in use.
var attachedTransports sync.Map // weak.Pointer[netHTTP.Transport] to *sync.Map

// tlsSetup is what tells the transports of two connections apart.
type tlsSetup struct {
	insecureSkipVerify bool
	handshakeTimeout   time.Duration
	ca, cert, key      string
	// A certificate that is configured but resolves empty is an error, not none.
	noCA, noCert, noKey bool
}

func (t TLSConfig) setup() tlsSetup {
	return tlsSetup{
		insecureSkipVerify: t.InsecureSkipVerify, handshakeTimeout: t.HandshakeTimeout,
		ca: t.CA.ValueStatic, cert: t.Cert.ValueStatic, key: t.Key.ValueStatic,
		noCA: t.CA.IsEmpty(), noCert: t.Cert.IsEmpty(), noKey: t.Key.IsEmpty(),
	}
}

func (t TLSConfig) pooledTransport() (*netHTTP.Transport, error) {
	if err := t.Supported(); err != nil {
		return nil, err
	}
	key := t.setup()
	if pooled, ok := pooledTransports.Load(key); ok {
		return pooled.(*netHTTP.Transport), nil
	}
	transport := &netHTTP.Transport{IdleConnTimeout: 90 * time.Second, MaxIdleConnsPerHost: 16}
	if !t.IsEmpty() {
		config, err := t.TLSClientConfig()
		if err != nil {
			return nil, err
		}
		transport.TLSClientConfig = config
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
	key := t.setup()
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
