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

// Supported reports settings that this build cannot apply: any, since without
// an attached transport requests go through the runtime's fetch, whose
// certificates, checks and timeouts are its own.
func (t TLSConfig) Supported() error {
	if !t.IsEmpty() {
		return fmt.Errorf("the connection's tls settings: %w", dbcontext.ErrWebAssembly)
	}
	return nil
}
