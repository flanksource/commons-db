package inject

import (
	"encoding/base64"
	"fmt"
	netHTTP "net/http"
	"net/url"
	"strings"
	"time"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/models"
)

// Header is the credential of an HTTPS connection as a proxy adds it to a
// request.
type Header struct {
	// Origin is scheme://host[:port], the only place the credential may go.
	Origin string
	// Name and Prefix are the header and what precedes Value in it, such as
	// Authorization and "Bearer ".
	Name, Prefix, Value string
	// ExpiresAt is when Value stops working; zero when it does not.
	ExpiresAt time.Time
}

// Headers is the credential a proxy adds for a hydrated connection, one for
// each address it has. A type whose credential is not a header, and one sent
// without TLS, is an error.
func Headers(hydrated *models.Connection) ([]Header, error) {
	header, addresses, err := credential(hydrated)
	if err != nil {
		return nil, err
	}
	if hydrated.ExpiresAt != nil {
		header.ExpiresAt = *hydrated.ExpiresAt
	}
	headers := make([]Header, 0, len(addresses))
	for _, address := range addresses {
		parsed, err := url.Parse(strings.TrimSpace(address))
		if err != nil || parsed.Host == "" {
			return nil, fmt.Errorf("a %s connection needs an address to be proxied", hydrated.Type)
		}
		if parsed.Scheme != "https" {
			return nil, fmt.Errorf("%s://%s is not https, so its credential cannot be proxied", parsed.Scheme, parsed.Host)
		}
		at := header
		at.Origin = parsed.Scheme + "://" + parsed.Host
		headers = append(headers, at)
	}
	return headers, nil
}

func credential(hydrated *models.Connection) (Header, []string, error) {
	address := hydrated.URL
	switch hydrated.Type {
	case models.ConnectionTypeGithub:
		if hydrated.Password == "" {
			return Header{}, nil, fmt.Errorf("the github connection has no token: one with an App key needs access: temporary")
		}
		return bearer(hydrated.Password), []string{or(address, "https://api.github.com")}, nil
	case models.ConnectionTypeOpenAI:
		return bearer(hydrated.Password), []string{or(address, "https://api.openai.com")}, nil
	case models.ConnectionTypeAnthropic:
		return Header{Name: "X-Api-Key", Value: hydrated.Password}, []string{or(address, "https://api.anthropic.com")}, nil
	case models.ConnectionTypeOpenSearch, models.ConnectionTypeElasticSearch:
		header, err := httpHeader(hydrated)
		if urls := hydrated.Properties["urls"]; urls != "" {
			return header, strings.Split(urls, ","), err
		}
		return header, []string{address}, err
	case models.ConnectionTypeHTTP, models.ConnectionTypePrometheus, models.ConnectionTypeLoki, models.ConnectionTypeJaeger:
		header, err := httpHeader(hydrated)
		return header, []string{address}, err
	}
	return Header{}, nil, fmt.Errorf("mode: proxied is not possible for a %s connection: no proxy can hold its credential", hydrated.Type)
}

func httpHeader(hydrated *models.Connection) (Header, error) {
	var http connection.HTTPConnection
	if err := http.FromModel(*hydrated); err != nil {
		return Header{}, err
	}
	// A header says nothing of the connection's TLS settings, so a build that
	// refuses them for its own requests does not hand the credential on either.
	if err := http.TLS.Supported(); err != nil {
		return Header{}, err
	}
	headers, err := http.HeaderValues()
	if err != nil {
		return Header{}, err
	}
	login := !http.Bearer.IsEmpty() || !http.Password.IsEmpty()
	switch {
	case len(http.Headers) > 1, len(http.Headers) == 1 && login:
		// Leaving some out would only show as a refusal by the server.
		return Header{}, fmt.Errorf("mode: proxied holds one header, and the %s connection sends more than one", hydrated.Type)
	case len(http.Headers) == 1:
		name := netHTTP.CanonicalHeaderKey(http.Headers[0].Name)
		return Header{Name: name, Value: headers.Get(name)}, nil
	case !http.Bearer.IsEmpty():
		return bearer(http.Bearer.ValueStatic), nil
	case !http.Password.IsEmpty():
		login := http.Username.ValueStatic + ":" + http.Password.ValueStatic
		return Header{Name: "Authorization", Prefix: "Basic ", Value: base64.StdEncoding.EncodeToString([]byte(login))}, nil
	}
	return Header{}, fmt.Errorf("mode: proxied needs a password, a bearer token or a header on the %s connection", hydrated.Type)
}

func bearer(token string) Header {
	return Header{Name: "Authorization", Prefix: "Bearer ", Value: token}
}

func or(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
