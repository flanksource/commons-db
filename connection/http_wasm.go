package connection

import (
	"fmt"
	netHTTP "net/http"
	"net/url"

	"github.com/flanksource/commons/http"

	dbcontext "github.com/flanksource/commons-db/context"
)

// No proxy:// URL is expanded in a WebAssembly build, so none is registered.
func (h HTTPConnection) apiServerClient() (*http.Client, error) { return nil, nil }

func (h HTTPConnection) apiServerTransport(*url.URL) (netHTTP.RoundTripper, error) { return nil, nil }

// supported refuses the settings that net/http ignores where requests go through
// the runtime's fetch, whose certificates and checks are the runtime's own.
func (t TLSConfig) supported() error {
	if t.InsecureSkipVerify || !t.CA.IsEmpty() || !t.Cert.IsEmpty() || !t.Key.IsEmpty() {
		return fmt.Errorf("the connection's tls settings: %w", dbcontext.ErrWebAssembly)
	}
	return nil
}
