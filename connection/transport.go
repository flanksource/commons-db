package connection

import (
	gocontext "context"
	"crypto/tls"
	"errors"
	"fmt"
	netHTTP "net/http"
	"net/url"
	"runtime"
	"time"

	"k8s.io/client-go/rest"

	dbcontext "github.com/flanksource/commons-db/context"
	dutyKubernetes "github.com/flanksource/commons-db/kubernetes"
)

const isWebAssembly = runtime.GOARCH == "wasm"

// transportSettings are what a connection asks of a transport it did not make.
type transportSettings struct {
	TLS              *tls.Config
	HandshakeTimeout time.Duration
	Proxy            func(*netHTTP.Request) (*url.URL, error)
}

func (s transportSettings) isEmpty() bool {
	return s.TLS == nil && s.HandshakeTimeout == 0 && s.Proxy == nil
}

// An attachment supplies routing, not a server name, trust roots or a client identity.
func verifying(base netHTTP.RoundTripper) netHTTP.RoundTripper {
	transport, ok := base.(*netHTTP.Transport)
	if !ok || transport.TLSClientConfig == nil {
		return base
	}
	return cloneTransport(transport)
}

func cloneTransport(transport *netHTTP.Transport) *netHTTP.Transport {
	clone := transport.Clone()
	if cfg := clone.TLSClientConfig; cfg != nil {
		cfg.InsecureSkipVerify = false
		cfg.ServerName = ""
		cfg.RootCAs = nil
		cfg.Certificates = nil
		cfg.GetClientCertificate = nil
		cfg.ClientSessionCache = nil
	}
	if clone.IdleConnTimeout == 0 {
		// Nothing closes the idle connections of a copy but this.
		clone.IdleConnTimeout = 90 * time.Second
	}
	return clone
}

// configureTransport is base with settings applied to a copy, or an error when
// base would ignore them.
func configureTransport(base netHTTP.RoundTripper, settings transportSettings) (netHTTP.RoundTripper, error) {
	transport, ok := base.(*netHTTP.Transport)
	if !ok {
		if settings.isEmpty() {
			return base, nil
		}
		return nil, fmt.Errorf("the connection's tls or proxy settings need an *http.Transport to apply them to, got %T", base)
	}
	if transport.DialTLS != nil || transport.DialTLSContext != nil { //nolint:staticcheck // a caller may still set it
		return nil, errors.New("the connection's tls or proxy settings cannot be applied to a transport that dials TLS itself: set DialContext on it instead of DialTLSContext")
	}
	if settings.isEmpty() {
		return verifying(base), nil
	}
	if isWebAssembly && transport.Dial == nil && transport.DialContext == nil { //nolint:staticcheck // a caller may still set it
		return nil, fmt.Errorf("the connection's tls or proxy settings, without an http transport that has a DialContext: %w", dbcontext.ErrWebAssembly)
	}
	configured := cloneTransport(transport)
	if settings.TLS != nil {
		configured.TLSClientConfig = overlayTLS(configured.TLSClientConfig, settings.TLS)
	}
	if settings.HandshakeTimeout != 0 {
		configured.TLSHandshakeTimeout = settings.HandshakeTimeout
	}
	if settings.Proxy != nil {
		configured.Proxy = settings.Proxy
	}
	return configured, nil
}

// overlayTLS sets on base what the connection chose. Whether its server is
// verified, and against which CA, never comes from a base that verifies nothing.
func overlayTLS(base, chosen *tls.Config) *tls.Config {
	if base == nil {
		return chosen
	}
	merged := base.Clone()
	merged.InsecureSkipVerify = chosen.InsecureSkipVerify
	if chosen.RootCAs != nil || chosen.InsecureSkipVerify {
		merged.RootCAs = chosen.RootCAs
	}
	if len(chosen.Certificates) > 0 || chosen.GetClientCertificate != nil {
		merged.Certificates, merged.GetClientCertificate = chosen.Certificates, chosen.GetClientCertificate
	}
	if chosen.ServerName != "" {
		merged.ServerName = chosen.ServerName
	}
	if len(chosen.NextProtos) > 0 {
		merged.NextProtos = chosen.NextProtos
	}
	merged.MinVersion = max(merged.MinVersion, chosen.MinVersion)
	return merged
}

func (t TLSConfig) configure(attached netHTTP.RoundTripper) (netHTTP.RoundTripper, error) {
	settings := transportSettings{HandshakeTimeout: t.HandshakeTimeout}
	if t.InsecureSkipVerify || !t.CA.IsEmpty() || !t.Cert.IsEmpty() || !t.Key.IsEmpty() {
		var err error
		if settings.TLS, err = t.TLSClientConfig(); err != nil {
			return nil, err
		}
	}
	return configureTransport(attached, settings)
}

// KubernetesAPI is a client of config's cluster that needs no client-go
// clientset. It goes through the transport attached with
// dbcontext.Context.WithHTTPTransport, if any, and applies config's TLS, proxy
// and credentials to it. A config with a transport or dialer of its own keeps it.
// With an attached transport the config's CA file is read once, here, so make a
// new client after it changes.
func KubernetesAPI(ctx gocontext.Context, config *rest.Config) (*dutyKubernetes.APIClient, error) {
	transport, err := kubernetesTransport(dbcontext.HTTPTransport(ctx), config)
	if err != nil {
		return nil, fmt.Errorf("reach the kubernetes api server %s: %w", config.Host, err)
	}
	return dutyKubernetes.NewAPIClient(config, transport)
}

func kubernetesTransport(attached netHTTP.RoundTripper, config *rest.Config) (netHTTP.RoundTripper, error) {
	if isWebAssembly && config.ExecProvider != nil {
		return nil, fmt.Errorf("the kubeconfig's exec credentials: %w", dbcontext.ErrWebAssembly)
	}
	if config.Transport != nil || config.Dial != nil || (attached == nil && !isWebAssembly) {
		return rest.TransportFor(config)
	}
	if attached == nil {
		attached = netHTTP.DefaultTransport
	}
	tlsConfig, err := rest.TLSConfigFor(config)
	if err != nil {
		return nil, err
	}
	configured, err := configureTransport(attached, transportSettings{TLS: tlsConfig, Proxy: config.Proxy})
	if err != nil {
		return nil, err
	}
	if transport, ok := configured.(*netHTTP.Transport); ok && config.DisableCompression {
		if configured == attached {
			transport = cloneTransport(transport)
		}
		transport.DisableCompression = true
		configured = transport
	}
	return rest.HTTPWrappersForConfig(config, configured)
}
