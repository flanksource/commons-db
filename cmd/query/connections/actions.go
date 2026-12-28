package connections

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	dbconnection "github.com/flanksource/commons-db/connection"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
	"github.com/flanksource/commons/http/middlewares/oauth"
)

// connectionActionsHandler powers the connection form's "Test" split-button:
//
//   - POST {prefix}/connection/resolve -> hydrates the draft (expanding
//     secret://, configmap:// and svc:// / ip:// / proxy:// / host:// workload
//     URLs against the cluster, plus templating) and returns the resolved values
//     with secrets masked, so the operator can see what the connection resolves to.
//   - POST {prefix}/connection/test    -> resolves as above, then probes
//     reachability of the resolved URL (TCP connect, plus an HTTP request for
//     http/https URLs).
//
// Both act on the unsaved form body, so they work before the connection is saved.
type connectionActionsHandler struct {
	prefix  string
	ctx     dbcontext.Context
	virtual VirtualConnectionProvider
	next    http.Handler
}

func newConnectionActionsHandler(prefix string, ctx dbcontext.Context, next http.Handler) *connectionActionsHandler {
	return &connectionActionsHandler{prefix: strings.TrimRight(prefix, "/"), ctx: ctx, next: next}
}

// resolvedConnection is the masked, hydrated view returned by /connection/resolve.
type resolvedConnection struct {
	Type        string            `json:"type"`
	Namespace   string            `json:"namespace,omitempty"`
	URL         string            `json:"url,omitempty"`
	Username    string            `json:"username,omitempty"`
	Password    string            `json:"password,omitempty"`
	Certificate string            `json:"certificate,omitempty"`
	Properties  map[string]string `json:"properties,omitempty"`
	Secrets     map[string]string `json:"secrets,omitempty"`
}

// testResult is the outcome returned by /connection/test.
type testResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	URL     string `json:"url,omitempty"`
}

func (h *connectionActionsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rel := strings.Trim(strings.TrimPrefix(strings.TrimSuffix(r.URL.Path, "/"), h.prefix), "/")
	if r.Method != http.MethodPost || (rel != "connection/resolve" && rel != "connection/test") {
		h.next.ServeHTTP(w, r)
		return
	}

	conn, draftID, err := decodeConnectionDraft(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := h.mergeStoredDraftSecrets(draftID, conn); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	draft := cloneConnection(conn)
	if _, err := dbcontext.HydrateConnection(h.ctx, conn); err != nil {
		http.Error(w, fmt.Sprintf("resolve connection: %v", err), http.StatusUnprocessableEntity)
		return
	}

	if rel == "connection/resolve" {
		writeJSON(w, maskedConnection(conn, draft))
		return
	}
	if usesHostAccess(draft.URL) {
		writeJSON(w, testResult{Message: "the url is an oidc or connection reference, and a test would show what it resolves to"})
		return
	}
	writeJSON(w, testConnection(h.ctx, conn))
}

// decodeConnectionDraft reads the request body into a Connection. Unlike the CRUD
// path it does not require a name (the operator may test before naming), but a
// type is needed to pick the URL scheme.
func decodeConnectionDraft(r *http.Request) (*models.Connection, string, error) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, "", fmt.Errorf("decode request body: %w", err)
	}
	draftID, _ := body["id"].(string)
	delete(body, "id")
	data, err := json.Marshal(body)
	if err != nil {
		return nil, "", fmt.Errorf("encode connection body: %w", err)
	}
	var c models.Connection
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, "", fmt.Errorf("invalid connection: %w", err)
	}
	if c.Type == "" {
		return nil, "", fmt.Errorf("connection type is required")
	}
	return &c, strings.TrimSpace(draftID), nil
}

// mergeStoredDraftSecrets mirrors update semantics for edit-form tests. The
// connection API never returns passwords or certificates, so an unchanged edit
// draft has blank secret fields even though the stored connection has values.
// A virtual connection cannot be edited and is listed with its URL redacted
// too, so its draft is replaced by the stored connection outright.
func (h *connectionActionsHandler) mergeStoredDraftSecrets(draftID string, draft *models.Connection) error {
	if draftID == "" {
		return nil
	}
	existing, err := lookupConnection(h.ctx, h.virtual, h.ctx.DB(), draftID)
	if err != nil {
		return fmt.Errorf("load stored connection for test: %w", err)
	}
	if existing.Virtual {
		*draft = *cloneConnection(existing)
		return nil
	}
	if draft.Password == "" {
		draft.Password = existing.Password
	}
	if draft.Certificate == "" {
		draft.Certificate = existing.Certificate
	}
	draft.Secrets = mergeBlankSecrets(existing.Secrets, draft.Secrets)
	return nil
}

// maskedConnection returns the hydrated connection with secrets mid-masked so
// resolved values are visible without exposing credentials. A value that draft,
// the connection before that, takes from this host's own access is a credential in
// any field.
func maskedConnection(c, draft *models.Connection) resolvedConnection {
	var secrets map[string]string
	if c.Secrets != nil {
		secrets = make(map[string]string, len(c.Secrets))
		for name, secret := range c.Secrets {
			secrets[name] = MaskValue(secret.String())
		}
	}
	masked := resolvedConnection{
		Secrets:     secrets,
		Type:        c.Type,
		Namespace:   c.Namespace,
		URL:         redactConnectionURL(c.URL),
		Username:    c.Username,
		Password:    MaskValue(c.Password),
		Certificate: MaskValue(c.Certificate),
		Properties:  redactConnectionProperties(c.Properties),
	}
	if usesHostAccess(draft.URL) {
		masked.URL = MaskValue(c.URL)
	}
	if usesHostAccess(draft.Username) {
		masked.Username = MaskValue(c.Username)
	}
	for name, value := range draft.Properties {
		if name != dbcontext.NestedConnectionProperty && usesHostAccess(value) {
			masked.Properties[name] = MaskValue(c.Properties[name])
		}
	}
	return masked
}

// testConnection probes the resolved URL: a TCP connect proves the host:port is
// reachable, and http/https URLs additionally report the response status.
func testConnection(ctx dbcontext.Context, c *models.Connection) testResult {
	if c.Type == models.ConnectionTypeKubernetes {
		info, err := discoverKubernetes(ctx, ctx, c)
		if err != nil {
			return testResult{OK: false, Message: err.Error()}
		}
		return testResult{OK: true, Message: info.Product + " " + info.Version}
	}
	if c.Type == models.ConnectionTypeJira {
		info, err := discoverJira(ctx, ctx, c)
		if err != nil {
			return testResult{OK: false, Message: sanitizeConnectionError(err, c)}
		}
		return testResult{OK: true, Message: fmt.Sprintf("%s as %s", info.Details["site"], info.User)}
	}
	if c.Type == models.ConnectionTypeOpenTelemetry {
		openTelemetry, err := dbconnection.NewOpenTelemetry(c)
		if err != nil {
			return testResult{OK: false, Message: err.Error()}
		}
		nested, err := openTelemetry.ResolveOpenSearch(ctx)
		if err != nil {
			return testResult{OK: false, Message: err.Error()}
		}
		return testConnection(ctx, nested)
	}
	if c.URL == "" {
		return testResult{OK: false, Message: "connection has no URL to test"}
	}
	displayURL := redactConnectionURL(c.URL)
	host, scheme, ok := dialTarget(c.URL, c.Type)
	if !ok {
		return testResult{OK: false, Message: fmt.Sprintf("cannot determine host from url %q", displayURL), URL: displayURL}
	}

	dialCtx, cancel := ctx.WithTimeout(5 * time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", host)
	if err != nil {
		return testResult{OK: false, Message: fmt.Sprintf("TCP connect to %s failed: %v", host, err), URL: displayURL}
	}
	_ = conn.Close()

	if scheme == "http" || scheme == "https" {
		return httpProbe(ctx, c, displayURL)
	}
	return testResult{OK: true, Message: fmt.Sprintf("TCP connect to %s succeeded", host), URL: displayURL}
}

// dialTarget resolves a connection URL to a host:port for the TCP reachability
// probe. It understands both URL-form DSNs (scheme://host:port/...) and the
// ADO/key-value DSNs that SQL Server accepts
// (e.g. "server=host;port=1433;database=db;..."), which url.Parse cannot handle.
// connType seeds the default port when the DSN omits one.
func dialTarget(rawURL, connType string) (hostPort, scheme string, ok bool) {
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		port := u.Port()
		if port == "" {
			port = defaultPort(u.Scheme)
		}
		if port == "" {
			return u.Host, u.Scheme, true
		}
		return net.JoinHostPort(u.Hostname(), port), u.Scheme, true
	}

	if host, _, port := parseKeyValueDSN(rawURL); host != "" {
		if port == "" {
			port = defaultPort(connType)
		}
		if port == "" {
			return host, connType, true
		}
		return net.JoinHostPort(host, port), connType, true
	}
	return "", "", false
}

// odbcPrefix starts a key-value connection string that quotes as ODBC does.
const odbcPrefix = "odbc:"

// splitKeyValueDSN splits a key-value connection string into its fields at the
// semicolons outside a quoted value, as the SQL Server driver does: "..."
// quotes, or {...} in an ODBC one, and the closing quote doubled is a literal
// one. closed is false when a quote never ends, so that the fields after it
// cannot be told apart.
func splitKeyValueDSN(dsn string) (fields []string, closed bool) {
	dsn, odbc := strings.CutPrefix(dsn, odbcPrefix)
	opening, closing := byte('"'), byte('"')
	if odbc {
		opening, closing = '{', '}'
	}
	start, quoted := 0, false
	for i := 0; i < len(dsn); i++ {
		switch {
		case quoted && dsn[i] == closing:
			if i+1 < len(dsn) && dsn[i+1] == closing {
				i++
			} else {
				quoted = false
			}
		case quoted:
		case dsn[i] == opening:
			// An ODBC brace quotes only as the first character of a value.
			_, value, valued := strings.Cut(dsn[start:i], "=")
			quoted = !odbc || valued && strings.TrimSpace(value) == ""
		case dsn[i] == ';':
			fields, start = append(fields, dsn[start:i]), i+1
		}
	}
	return append(fields, dsn[start:]), !quoted
}

// keyValueDSNFields yields the lower-case key and unquoted value of each field
// of a key-value connection string.
func keyValueDSNFields(dsn string) iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		fields, _ := splitKeyValueDSN(dsn)
		for _, field := range fields {
			key, value, found := strings.Cut(field, "=")
			if !found {
				continue
			}
			value = strings.TrimSpace(value)
			quotes := `""`
			if strings.HasPrefix(dsn, odbcPrefix) {
				quotes = "{}"
			}
			if len(value) > 1 && value[0] == quotes[0] && value[len(value)-1] == quotes[1] {
				value = strings.ReplaceAll(value[1:len(value)-1], strings.Repeat(quotes[1:], 2), quotes[1:])
			}
			if !yield(strings.ToLower(strings.TrimSpace(key)), value) {
				return
			}
		}
	}
}

// parseKeyValueDSN extracts the host, named instance and port from a
// semicolon-delimited ADO/key-value connection string. An explicit "port" key
// takes precedence over a port embedded in the server value (e.g.
// "server=host,1433").
func parseKeyValueDSN(dsn string) (host, instance, port string) {
	var serverPort, explicitPort string
	for key, value := range keyValueDSNFields(dsn) {
		switch key {
		case "server", "data source", "address", "addr", "network address":
			host, instance, serverPort = splitServerValue(value)
		case "port":
			explicitPort = value
		}
	}
	return host, instance, cmp.Or(explicitPort, serverPort)
}

// splitServerValue parses a SQL Server "server" value, stripping an optional
// "tcp:" prefix and splitting off a "\instance" suffix and a trailing ",port".
func splitServerValue(v string) (host, instance, port string) {
	host = strings.TrimPrefix(strings.TrimPrefix(v, "tcp:"), "np:")
	if i := strings.LastIndex(host, ","); i >= 0 {
		host, port = host[:i], strings.TrimSpace(host[i+1:])
	}
	host, instance, _ = strings.Cut(host, `\`)
	return strings.TrimSpace(host), strings.TrimSpace(instance), port
}

func httpProbe(ctx dbcontext.Context, c *models.Connection, displayURL string) testResult {
	target, err := validatedHTTPProbeTarget(c.URL)
	if err != nil {
		return testResult{OK: false, Message: err.Error(), URL: displayURL}
	}
	probeConnection := *c
	if !isHTTPAuthConnectionType(probeConnection.Type) {
		probeConnection.Type = models.ConnectionTypeHTTP
	}
	httpConnection, err := dbconnection.NewHTTPConnection(ctx, probeConnection)
	if err != nil {
		return testResult{OK: false, Message: fmt.Sprintf("HTTP authentication setup failed: %v", redactError(err, c.URL, displayURL)), URL: displayURL}
	}
	transport, err := newHTTPProbeTransport(httpConnection, target)
	if err != nil {
		return testResult{OK: false, Message: fmt.Sprintf("HTTP authentication setup failed: %v", redactError(err, c.URL, displayURL)), URL: displayURL}
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   8 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	probeURL := "http://connection-probe.invalid/"
	if target.url.Scheme == "https" {
		probeURL = "https://connection-probe.invalid/"
	}
	// Bound by the caller's context so a batched health check cannot outrun its
	// budget on a host that accepts the connection and then stalls.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return testResult{OK: false, Message: fmt.Sprintf("HTTP request failed: %v", err), URL: displayURL}
	}
	req.Host = target.hostHeader
	resp, err := client.Do(req)
	if err != nil {
		return testResult{OK: false, Message: fmt.Sprintf("HTTP request failed: %v", redactError(err, c.URL, displayURL)), URL: displayURL}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return testResult{
			OK:      false,
			Message: fmt.Sprintf("HTTP %s: authentication failed", resp.Status),
			URL:     displayURL,
		}
	}
	return testResult{
		OK:      resp.StatusCode < 500,
		Message: fmt.Sprintf("HTTP %s", resp.Status),
		URL:     displayURL,
	}
}

type httpProbeTarget struct {
	url        *url.URL
	hostPort   string
	hostHeader string
}

// newHTTPProbeTransport preserves configured authentication and TLS while
// pinning the request to the validated connection target.
func newHTTPProbeTransport(conn dbconnection.HTTPConnection, target *httpProbeTarget) (http.RoundTripper, error) {
	tlsConfig := &tls.Config{
		ServerName:         target.url.Hostname(),
		InsecureSkipVerify: conn.TLS.InsecureSkipVerify, //nolint:gosec // explicit per-connection opt-in
	}
	if !conn.TLS.CA.IsEmpty() {
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM([]byte(conn.TLS.CA.ValueStatic)) {
			return nil, fmt.Errorf("invalid TLS CA certificate")
		}
		tlsConfig.RootCAs = roots
	}
	if conn.TLS.Cert.IsEmpty() != conn.TLS.Key.IsEmpty() {
		return nil, fmt.Errorf("mTLS requires both a client certificate and private key")
	}
	if !conn.TLS.Cert.IsEmpty() {
		certificate, err := tls.X509KeyPair([]byte(conn.TLS.Cert.ValueStatic), []byte(conn.TLS.Key.ValueStatic))
		if err != nil {
			return nil, fmt.Errorf("invalid mTLS client certificate or private key: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{certificate}
	}

	headers, err := conn.HeaderValues()
	if err != nil {
		return nil, err
	}
	pinned := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, target.hostPort)
		},
		TLSClientConfig:     tlsConfig,
		TLSHandshakeTimeout: conn.TLS.HandshakeTimeout,
	}
	base := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		maps.Copy(req.Header, headers)
		return pinned.RoundTrip(req)
	})
	if !conn.HTTPBasicAuth.IsEmpty() {
		return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			req.SetBasicAuth(conn.GetUsername(), conn.GetPassword())
			return base.RoundTrip(req)
		}), nil
	}
	if !conn.Bearer.IsEmpty() {
		return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			req.Header.Set("Authorization", "Bearer "+conn.Bearer.ValueStatic)
			return base.RoundTrip(req)
		}), nil
	}
	if !conn.OAuth.IsEmpty() {
		return oauth.NewOauthTransport(oauth.OauthConfig{
			ClientID:     conn.OAuth.ClientID.String(),
			ClientSecret: conn.OAuth.ClientSecret.String(),
			TokenURL:     conn.OAuth.TokenURL,
			Params:       conn.OAuth.Params,
			Scopes:       conn.OAuth.Scopes,
		}).RoundTripper(base), nil
	}
	return base, nil
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func validatedHTTPProbeTarget(rawURL string) (*httpProbeTarget, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid HTTP URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("HTTP probe requires http or https URL")
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("HTTP probe requires a URL host")
	}
	port := u.Port()
	if port == "" {
		port = defaultPort(u.Scheme)
	}
	if port == "" {
		return nil, fmt.Errorf("HTTP probe requires a URL port")
	}

	probeURL := *u
	probeURL.User = nil
	return &httpProbeTarget{
		url:        &probeURL,
		hostPort:   net.JoinHostPort(u.Hostname(), port),
		hostHeader: u.Host,
	}, nil
}

func redactConnectionURL(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	if u, err := url.Parse(rawURL); err == nil && u.Scheme != "" && !strings.HasPrefix(rawURL, odbcPrefix) {
		redacted := *u
		redacted.User = nil
		q := redacted.Query()
		for key, vals := range q {
			if isSensitiveCredentialKey(key) {
				for i := range vals {
					vals[i] = "redacted"
				}
				q[key] = vals
			}
		}
		redacted.RawQuery = q.Encode()
		return redacted.String()
	}
	return redactKeyValueDSN(rawURL)
}

func redactKeyValueDSN(dsn string) string {
	parts, closed := splitKeyValueDSN(dsn)
	if !closed {
		return "redacted"
	}
	for i, part := range parts {
		key, val, found := strings.Cut(part, "=")
		if !found || !isSensitiveCredentialKey(key) {
			continue
		}
		parts[i] = key + "=" + MaskValue(val)
	}
	prefix := ""
	if strings.HasPrefix(dsn, odbcPrefix) {
		prefix = odbcPrefix
	}
	return prefix + strings.Join(parts, ";")
}

func redactConnectionProperties(properties map[string]string) map[string]string {
	if len(properties) == 0 {
		return properties
	}
	out := make(map[string]string, len(properties))
	for key, value := range properties {
		switch {
		case key == dbcontext.HeadersProperty:
			out[key] = maskHeaders(value)
		case isSensitiveCredentialKey(key):
			out[key] = MaskValue(value)
		default:
			out[key] = value
		}
	}
	return out
}

// maskHeaders keeps the names of an HTTP connection's headers.
func maskHeaders(property string) string {
	var headers []types.EnvVar
	if err := json.Unmarshal([]byte(property), &headers); err != nil {
		return MaskValue(property)
	}
	for i := range headers {
		headers[i].ValueStatic = MaskValue(headers[i].ValueStatic)
	}
	masked, err := json.Marshal(headers)
	if err != nil {
		return MaskValue(property)
	}
	return string(masked)
}

func isSensitiveCredentialKey(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	key = strings.ReplaceAll(key, "-", "_")
	key = strings.ReplaceAll(key, " ", "_")
	switch key {
	case "password", "pwd", "pass", "passwd", "secret", "token", "bearer",
		"access_token", "refresh_token", "api_key", "apikey", "client_secret",
		"user", "username", "user_id", "userid", "uid":
		return true
	default:
		return false
	}
}

func redactError(err error, rawURL, displayURL string) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s", strings.ReplaceAll(err.Error(), rawURL, displayURL))
}

// defaultPort maps a URL scheme to its conventional port for the reachability
// probe when the URL omits one.
func defaultPort(scheme string) string {
	switch scheme {
	case "http":
		return "80"
	case "https":
		return "443"
	case "postgres", "postgresql":
		return "5432"
	case "mysql":
		return "3306"
	case "sqlserver", "sql_server", "mssql":
		return "1433"
	case "clickhouse":
		return "9000"
	case "mongodb":
		return "27017"
	case "redis":
		return "6379"
	default:
		return ""
	}
}
