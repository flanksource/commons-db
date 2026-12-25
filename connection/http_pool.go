package connection

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	netHTTP "net/http"
	"sync"
	"time"
)

// pooledTransports holds one transport per TLS setup. A transport owns its idle
// connections, so one made per request pays a handshake every time and leaves
// its connection behind. Who a request is from is in its headers, so
// connections that differ only in credentials can share one.
var pooledTransports sync.Map // [sha256.Size]byte to *netHTTP.Transport

func (t TLSConfig) pooledTransport() (*netHTTP.Transport, error) {
	if err := t.supported(); err != nil {
		return nil, err
	}
	setup, err := json.Marshal([]any{t.InsecureSkipVerify, t.HandshakeTimeout, t.CA.ValueStatic, t.Cert.ValueStatic, t.Key.ValueStatic,
		// A certificate that is configured but resolves empty is an error, not none.
		t.CA.IsEmpty(), t.Cert.IsEmpty(), t.Key.IsEmpty()})
	if err != nil {
		return nil, fmt.Errorf("identify TLS setup: %w", err)
	}
	key := sha256.Sum256(setup)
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
