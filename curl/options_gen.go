// Code generated from curl-8_24_0 docs/cmdline-opts. See COPYING.curl. DO NOT EDIT.
package curl

import "io"

type CertType string

const (
	CertTypePEM  CertType = "PEM"
	CertTypeDER  CertType = "DER"
	CertTypeP12  CertType = "P12"
	CertTypeENG  CertType = "ENG"
	CertTypePROV CertType = "PROV"
)

type Delegation string

const (
	DelegationNone   Delegation = "none"
	DelegationPolicy Delegation = "policy"
	DelegationAlways Delegation = "always"
)

type FTPSSLCccMode string

const (
	FTPSSLCccModeActive  FTPSSLCccMode = "active"
	FTPSSLCccModePassive FTPSSLCccMode = "passive"
)

type HttpsigAlgo string

const (
	HttpsigAlgoEd25519    HttpsigAlgo = "ed25519"
	HttpsigAlgoHmacSha256 HttpsigAlgo = "hmac-sha256"
)

type KeyType string

const (
	KeyTypePEM  KeyType = "PEM"
	KeyTypeDER  KeyType = "DER"
	KeyTypeENG  KeyType = "ENG"
	KeyTypePROV KeyType = "PROV"
)

type Krb string

const (
	KrbClear        Krb = "clear"
	KrbSafe         Krb = "safe"
	KrbConfidential Krb = "confidential"
	KrbPrivate      Krb = "private"
)

type ProxyCertType string

const (
	ProxyCertTypePEM  ProxyCertType = "PEM"
	ProxyCertTypeDER  ProxyCertType = "DER"
	ProxyCertTypeP12  ProxyCertType = "P12"
	ProxyCertTypeENG  ProxyCertType = "ENG"
	ProxyCertTypePROV ProxyCertType = "PROV"
)

type ProxyKeyType string

const (
	ProxyKeyTypePEM  ProxyKeyType = "PEM"
	ProxyKeyTypeDER  ProxyKeyType = "DER"
	ProxyKeyTypeENG  ProxyKeyType = "ENG"
	ProxyKeyTypePROV ProxyKeyType = "PROV"
)

type ProxyTlsauthtype string

const (
	ProxyTlsauthtypeSRP ProxyTlsauthtype = "SRP"
)

type TLSMax string

const (
	TLSMaxDefault TLSMax = "default"
	TLSMax10      TLSMax = "1.0"
	TLSMax11      TLSMax = "1.1"
	TLSMax12      TLSMax = "1.2"
	TLSMax13      TLSMax = "1.3"
)

type Tlsauthtype string

const (
	TlsauthtypeSRP Tlsauthtype = "SRP"
)

type AuthOptions struct {
	Anyauth         *bool       `json:"anyauth,omitempty" yaml:"anyauth,omitempty" curl:"anyauth" help:"Pick any authentication method"`
	AwsSigv4        string      `json:"awsSigv4,omitempty" yaml:"awsSigv4,omitempty" curl:"aws-sigv4" help:"AWS V4 signature auth"`
	Basic           *bool       `json:"basic,omitempty" yaml:"basic,omitempty" curl:"basic" help:"HTTP Basic Authentication"`
	Delegation      Delegation  `json:"delegation,omitempty" yaml:"delegation,omitempty" curl:"delegation" help:"GSS-API delegation permission" enum:"none,policy,always" default:"none"`
	Digest          *bool       `json:"digest,omitempty" yaml:"digest,omitempty" curl:"digest" help:"HTTP Digest Authentication"`
	FTPAccount      string      `json:"ftpAccount,omitempty" yaml:"ftpAccount,omitempty" curl:"ftp-account" help:"Account data string"`
	HttpsigAlgo     HttpsigAlgo `json:"httpsigAlgo,omitempty" yaml:"httpsigAlgo,omitempty" curl:"httpsig-algo" help:"Algorithm for HTTP Message Signatures" enum:"ed25519,hmac-sha256"`
	HttpsigHeaders  string      `json:"httpsigHeaders,omitempty" yaml:"httpsigHeaders,omitempty" curl:"httpsig-headers" help:"Components to sign for HTTP Message Signatures"`
	HttpsigKey      string      `json:"httpsigKey,omitempty" yaml:"httpsigKey,omitempty" curl:"httpsig-key" help:"Key for HTTP Message Signatures"`
	HttpsigKeyid    string      `json:"httpsigKeyid,omitempty" yaml:"httpsigKeyid,omitempty" curl:"httpsig-keyid" help:"Key identifier for HTTP Message Signatures"`
	LocationTrusted *bool       `json:"locationTrusted,omitempty" yaml:"locationTrusted,omitempty" curl:"location-trusted" help:"As --location, but send secrets to other hosts"`
	LoginOptions    string      `json:"loginOptions,omitempty" yaml:"loginOptions,omitempty" curl:"login-options" help:"Server login options"`
	Negotiate       *bool       `json:"negotiate,omitempty" yaml:"negotiate,omitempty" curl:"negotiate" help:"Use HTTP Negotiate (SPNEGO) authentication"`
	Netrc           *bool       `json:"netrc,omitempty" yaml:"netrc,omitempty" curl:"netrc" help:"Must read .netrc for username and password"`
	NetrcFile       string      `json:"netrcFile,omitempty" yaml:"netrcFile,omitempty" curl:"netrc-file" help:"Specify FILE for netrc"`
	NetrcOptional   *bool       `json:"netrcOptional,omitempty" yaml:"netrcOptional,omitempty" curl:"netrc-optional" help:"Use either .netrc or URL"`
	NTLM            *bool       `json:"ntlm,omitempty" yaml:"ntlm,omitempty" curl:"ntlm" help:"HTTP NTLM authentication"`
	OAUTH2Bearer    string      `json:"oauth2Bearer,omitempty" yaml:"oauth2Bearer,omitempty" curl:"oauth2-bearer" help:"OAuth 2 Bearer Token"`
	Pubkey          string      `json:"pubkey,omitempty" yaml:"pubkey,omitempty" curl:"pubkey" help:"SSH Public key filename"`
	SASLAuthzid     string      `json:"saslAuthzid,omitempty" yaml:"saslAuthzid,omitempty" curl:"sasl-authzid" help:"Identity for SASL PLAIN authentication"`
	SASLIr          *bool       `json:"saslIr,omitempty" yaml:"saslIr,omitempty" curl:"sasl-ir" help:"Initial response in SASL authentication"`
	ServiceName     string      `json:"serviceName,omitempty" yaml:"serviceName,omitempty" curl:"service-name" help:"SPNEGO service name"`
}
type ConnectionOptions struct {
	AbstractUnixSocket     string `json:"abstractUnixSocket,omitempty" yaml:"abstractUnixSocket,omitempty" curl:"abstract-unix-socket" help:"Connect via abstract Unix domain socket"`
	ConnectTimeout         string `json:"connectTimeout,omitempty" yaml:"connectTimeout,omitempty" curl:"connect-timeout" help:"Maximum time allowed to connect"`
	ContinueAt             string `json:"continueAt,omitempty" yaml:"continueAt,omitempty" curl:"continue-at" help:"Resumed transfer offset"`
	HappyEyeballsTimeoutMs *int   `json:"happyEyeballsTimeoutMs,omitempty" yaml:"happyEyeballsTimeoutMs,omitempty" curl:"happy-eyeballs-timeout-ms" help:"Time for IPv6 before IPv4"`
	Interface              string `json:"interface,omitempty" yaml:"interface,omitempty" curl:"interface" help:"Use network interface"`
	IPTos                  string `json:"ipTos,omitempty" yaml:"ipTos,omitempty" curl:"ip-tos" help:"Set IP Type of Service or Traffic Class"`
	KeepaliveCnt           *int   `json:"keepaliveCnt,omitempty" yaml:"keepaliveCnt,omitempty" curl:"keepalive-cnt" help:"Maximum number of keepalive probes"`
	KeepaliveTime          *int   `json:"keepaliveTime,omitempty" yaml:"keepaliveTime,omitempty" curl:"keepalive-time" help:"Interval time for keepalive probes"`
	LimitRate              string `json:"limitRate,omitempty" yaml:"limitRate,omitempty" curl:"limit-rate" help:"Limit transfer speed to RATE"`
	LocalPort              string `json:"localPort,omitempty" yaml:"localPort,omitempty" curl:"local-port" help:"Use a local port number within RANGE"`
	MaxFilesize            string `json:"maxFilesize,omitempty" yaml:"maxFilesize,omitempty" curl:"max-filesize" help:"Maximum file size to download"`
	Mptcp                  *bool  `json:"mptcp,omitempty" yaml:"mptcp,omitempty" curl:"mptcp" help:"Enable Multipath TCP"`
	NoKeepalive            *bool  `json:"noKeepalive,omitempty" yaml:"noKeepalive,omitempty" curl:"no-keepalive" help:"Disable TCP keepalive on the connection"`
	SpeedLimit             string `json:"speedLimit,omitempty" yaml:"speedLimit,omitempty" curl:"speed-limit" help:"Stop transfers slower than this"`
	SpeedTime              *int   `json:"speedTime,omitempty" yaml:"speedTime,omitempty" curl:"speed-time" help:"Trigger 'speed-limit' abort after this time"`
	TCPFastopen            *bool  `json:"tcpFastopen,omitempty" yaml:"tcpFastopen,omitempty" curl:"tcp-fastopen" help:"Use TCP Fast Open"`
	TCPNodelay             *bool  `json:"tcpNodelay,omitempty" yaml:"tcpNodelay,omitempty" curl:"tcp-nodelay" help:"Set TCP_NODELAY"`
	UnixSocket             string `json:"unixSocket,omitempty" yaml:"unixSocket,omitempty" curl:"unix-socket" help:"Connect through this Unix domain socket"`
	VlanPriority           *int   `json:"vlanPriority,omitempty" yaml:"vlanPriority,omitempty" curl:"vlan-priority" help:"Set VLAN priority"`
}
type DiagnosticsOptions struct {
	Trace       string   `json:"trace,omitempty" yaml:"trace,omitempty" curl:"trace" help:"Write a debug trace to FILE"`
	TraceAscii  string   `json:"traceAscii,omitempty" yaml:"traceAscii,omitempty" curl:"trace-ascii" help:"Like --trace, but without hex output"`
	TraceConfig []string `json:"traceConfig,omitempty" yaml:"traceConfig,omitempty" curl:"trace-config" help:"Details to log in trace/verbose output"`
	TraceIds    *bool    `json:"traceIds,omitempty" yaml:"traceIds,omitempty" curl:"trace-ids" help:"Transfer + connection ids in verbose output"`
	TraceTime   *bool    `json:"traceTime,omitempty" yaml:"traceTime,omitempty" curl:"trace-time" help:"Add time stamps to trace/verbose output"`
	Verbose     *bool    `json:"verbose,omitempty" yaml:"verbose,omitempty" curl:"verbose" help:"Make the operation more talkative"`
}
type DNSOptions struct {
	ConnectTo    []string `json:"connectTo,omitempty" yaml:"connectTo,omitempty" curl:"connect-to" help:"Connect to host2 instead of host1"`
	DNSInterface string   `json:"dnsInterface,omitempty" yaml:"dnsInterface,omitempty" curl:"dns-interface" help:"Interface to use for DNS requests"`
	DNSIpv4Addr  string   `json:"dnsIpv4Addr,omitempty" yaml:"dnsIpv4Addr,omitempty" curl:"dns-ipv4-addr" help:"IPv4 address to use for DNS requests"`
	DNSIpv6Addr  string   `json:"dnsIpv6Addr,omitempty" yaml:"dnsIpv6Addr,omitempty" curl:"dns-ipv6-addr" help:"IPv6 address to use for DNS requests"`
	DNSServers   string   `json:"dnsServers,omitempty" yaml:"dnsServers,omitempty" curl:"dns-servers" help:"DNS server addrs to use"`
	DohURL       string   `json:"dohURL,omitempty" yaml:"dohURL,omitempty" curl:"doh-url" help:"Resolve hostnames over DoH"`
	Ipv4         *bool    `json:"ipv4,omitempty" yaml:"ipv4,omitempty" curl:"ipv4" help:"Resolve names to IPv4 addresses"`
	Ipv6         *bool    `json:"ipv6,omitempty" yaml:"ipv6,omitempty" curl:"ipv6" help:"Resolve names to IPv6 addresses"`
	Resolve      []string `json:"resolve,omitempty" yaml:"resolve,omitempty" curl:"resolve" help:"Resolve host+port to address"`
}
type FTPOptions struct {
	DisableEprt          *bool  `json:"disableEprt,omitempty" yaml:"disableEprt,omitempty" curl:"disable-eprt" help:"Inhibit using EPRT or LPRT"`
	DisableEpsv          *bool  `json:"disableEpsv,omitempty" yaml:"disableEpsv,omitempty" curl:"disable-epsv" help:"Inhibit using EPSV"`
	FTPAlternativeToUser string `json:"ftpAlternativeToUser,omitempty" yaml:"ftpAlternativeToUser,omitempty" curl:"ftp-alternative-to-user" help:"String to replace USER [name]"`
	FTPPasv              *bool  `json:"ftpPasv,omitempty" yaml:"ftpPasv,omitempty" curl:"ftp-pasv" help:"Send PASV/EPSV instead of PORT"`
	FTPPort              string `json:"ftpPort,omitempty" yaml:"ftpPort,omitempty" curl:"ftp-port" help:"Send PORT instead of PASV"`
	FTPPret              *bool  `json:"ftpPret,omitempty" yaml:"ftpPret,omitempty" curl:"ftp-pret" help:"Send PRET before PASV"`
	FTPSkipPasvIP        *bool  `json:"ftpSkipPasvIP,omitempty" yaml:"ftpSkipPasvIP,omitempty" curl:"ftp-skip-pasv-ip" help:"Skip the IP address for PASV"`
	Krb                  Krb    `json:"krb,omitempty" yaml:"krb,omitempty" curl:"krb" help:"Enable Kerberos with security <level>" enum:"clear,safe,confidential,private"`
}
type HTTPOptions struct {
	AltSvc              []string `json:"altSvc,omitempty" yaml:"altSvc,omitempty" curl:"alt-svc" help:"Enable alt-svc with this cache file"`
	Compressed          *bool    `json:"compressed,omitempty" yaml:"compressed,omitempty" curl:"compressed" help:"Request compressed response"`
	Cookie              []string `json:"cookie,omitempty" yaml:"cookie,omitempty" curl:"cookie" help:"Send cookies from string/load from file"`
	CookieJar           string   `json:"cookieJar,omitempty" yaml:"cookieJar,omitempty" curl:"cookie-jar" help:"Save cookies to <filename> after operation"`
	DataAscii           []string `json:"dataAscii,omitempty" yaml:"dataAscii,omitempty" curl:"data-ascii" help:"HTTP POST ASCII data"`
	DataBinary          []string `json:"dataBinary,omitempty" yaml:"dataBinary,omitempty" curl:"data-binary" help:"HTTP POST binary data"`
	DataRaw             []string `json:"dataRaw,omitempty" yaml:"dataRaw,omitempty" curl:"data-raw" help:"HTTP POST data, '@' allowed"`
	DataUrlencode       []string `json:"dataUrlencode,omitempty" yaml:"dataUrlencode,omitempty" curl:"data-urlencode" help:"HTTP POST data URL encoded"`
	EtagCompare         string   `json:"etagCompare,omitempty" yaml:"etagCompare,omitempty" curl:"etag-compare" help:"Load ETag from file"`
	EtagSave            string   `json:"etagSave,omitempty" yaml:"etagSave,omitempty" curl:"etag-save" help:"Parse incoming ETag and save to a file"`
	Expect100Timeout    string   `json:"expect100Timeout,omitempty" yaml:"expect100Timeout,omitempty" curl:"expect100-timeout" help:"How long to wait for 100-continue"`
	Fail                *bool    `json:"fail,omitempty" yaml:"fail,omitempty" curl:"fail" help:"Fail fast with no output on HTTP errors"`
	FailWithBody        *bool    `json:"failWithBody,omitempty" yaml:"failWithBody,omitempty" curl:"fail-with-body" help:"Fail on HTTP errors but save the body"`
	Follow              *bool    `json:"follow,omitempty" yaml:"follow,omitempty" curl:"follow" help:"Follow redirects per spec"`
	Get                 *bool    `json:"get,omitempty" yaml:"get,omitempty" curl:"get" help:"Put the post data in the URL and use GET"`
	Hsts                []string `json:"hsts,omitempty" yaml:"hsts,omitempty" curl:"hsts" help:"Enable HSTS with this cache file"`
	HTTP09              *bool    `json:"http09,omitempty" yaml:"http09,omitempty" curl:"http0.9" help:"Allow HTTP/0.9 responses"`
	HTTP10              *bool    `json:"http10,omitempty" yaml:"http10,omitempty" curl:"http1.0" help:"Use HTTP/1.0"`
	HTTP11              *bool    `json:"http11,omitempty" yaml:"http11,omitempty" curl:"http1.1" help:"Use HTTP/1.1"`
	HTTP2               *bool    `json:"http2,omitempty" yaml:"http2,omitempty" curl:"http2" help:"Use HTTP/2"`
	HTTP2PriorKnowledge *bool    `json:"http2PriorKnowledge,omitempty" yaml:"http2PriorKnowledge,omitempty" curl:"http2-prior-knowledge" help:"Use HTTP/2 without HTTP/1.1 Upgrade"`
	HTTP3               *bool    `json:"http3,omitempty" yaml:"http3,omitempty" curl:"http3" help:"Use HTTP/3"`
	HTTP3Only           *bool    `json:"http3Only,omitempty" yaml:"http3Only,omitempty" curl:"http3-only" help:"Use HTTP/3 only"`
	JSON                []string `json:"json,omitempty" yaml:"json,omitempty" curl:"json" help:"HTTP POST JSON"`
	JunkSessionCookies  *bool    `json:"junkSessionCookies,omitempty" yaml:"junkSessionCookies,omitempty" curl:"junk-session-cookies" help:"Ignore session cookies read from file"`
	Location            *bool    `json:"location,omitempty" yaml:"location,omitempty" curl:"location" help:"Follow redirects"`
	MaxRedirs           *int     `json:"maxRedirs,omitempty" yaml:"maxRedirs,omitempty" curl:"max-redirs" help:"Maximum number of redirects allowed"`
	NoNpn               *bool    `json:"noNpn,omitempty" yaml:"noNpn,omitempty" curl:"no-npn" help:"Disable the NPN TLS extension"`
	NTLMWb              *bool    `json:"ntlmWb,omitempty" yaml:"ntlmWb,omitempty" curl:"ntlm-wb" help:"HTTP NTLM authentication with winbind"`
	Post301             *bool    `json:"post301,omitempty" yaml:"post301,omitempty" curl:"post301" help:"Do not switch to GET after a 301 redirect"`
	Post302             *bool    `json:"post302,omitempty" yaml:"post302,omitempty" curl:"post302" help:"Do not switch to GET after a 302 redirect"`
	Post303             *bool    `json:"post303,omitempty" yaml:"post303,omitempty" curl:"post303" help:"Do not switch to GET after a 303 redirect"`
	Raw                 *bool    `json:"raw,omitempty" yaml:"raw,omitempty" curl:"raw" help:"Do HTTP raw; no transfer decoding"`
	Referer             string   `json:"referer,omitempty" yaml:"referer,omitempty" curl:"referer" help:"Referrer URL"`
	RequestTarget       string   `json:"requestTarget,omitempty" yaml:"requestTarget,omitempty" curl:"request-target" help:"Specify the target for this request"`
	TrEncoding          *bool    `json:"trEncoding,omitempty" yaml:"trEncoding,omitempty" curl:"tr-encoding" help:"Request compressed transfer encoding"`
	UserAgent           string   `json:"userAgent,omitempty" yaml:"userAgent,omitempty" curl:"user-agent" help:"Send User-Agent <name> to server"`
}
type ProxyOptions struct {
	HaproxyClientip        string           `json:"haproxyClientip,omitempty" yaml:"haproxyClientip,omitempty" curl:"haproxy-clientip" help:"Set address in HAProxy PROXY"`
	HaproxyProtocol        *bool            `json:"haproxyProtocol,omitempty" yaml:"haproxyProtocol,omitempty" curl:"haproxy-protocol" help:"Send HAProxy PROXY protocol v1 header"`
	Noproxy                string           `json:"noproxy,omitempty" yaml:"noproxy,omitempty" curl:"noproxy" help:"List of hosts which do not use proxy"`
	Preproxy               string           `json:"preproxy,omitempty" yaml:"preproxy,omitempty" curl:"preproxy" help:"Use this proxy first"`
	Proxy                  string           `json:"proxy,omitempty" yaml:"proxy,omitempty" curl:"proxy" help:"Use this proxy"`
	ProxyAnyauth           *bool            `json:"proxyAnyauth,omitempty" yaml:"proxyAnyauth,omitempty" curl:"proxy-anyauth" help:"Pick any proxy authentication method"`
	ProxyBasic             *bool            `json:"proxyBasic,omitempty" yaml:"proxyBasic,omitempty" curl:"proxy-basic" help:"Use Basic authentication on the proxy"`
	ProxyCANative          *bool            `json:"proxyCANative,omitempty" yaml:"proxyCANative,omitempty" curl:"proxy-ca-native" help:"Load CA certs from the OS to verify proxy"`
	ProxyCacert            string           `json:"proxyCacert,omitempty" yaml:"proxyCacert,omitempty" curl:"proxy-cacert" help:"CA certificates to verify proxy against"`
	ProxyCapath            string           `json:"proxyCapath,omitempty" yaml:"proxyCapath,omitempty" curl:"proxy-capath" help:"CA directory to verify proxy against"`
	ProxyCert              string           `json:"proxyCert,omitempty" yaml:"proxyCert,omitempty" curl:"proxy-cert" help:"Set client certificate for proxy"`
	ProxyCertType          ProxyCertType    `json:"proxyCertType,omitempty" yaml:"proxyCertType,omitempty" curl:"proxy-cert-type" help:"Client certificate type for HTTPS proxy" enum:"PEM,DER,P12,ENG,PROV"`
	ProxyCiphers           string           `json:"proxyCiphers,omitempty" yaml:"proxyCiphers,omitempty" curl:"proxy-ciphers" help:"TLS 1.2 (1.1, 1.0) ciphers to use for proxy"`
	ProxyCrlfile           string           `json:"proxyCrlfile,omitempty" yaml:"proxyCrlfile,omitempty" curl:"proxy-crlfile" help:"Set a CRL list for proxy"`
	ProxyDigest            *bool            `json:"proxyDigest,omitempty" yaml:"proxyDigest,omitempty" curl:"proxy-digest" help:"Digest auth with the proxy"`
	ProxyHeader            []string         `json:"proxyHeader,omitempty" yaml:"proxyHeader,omitempty" curl:"proxy-header" help:"Pass custom header(s) to proxy"`
	ProxyHTTP2             *bool            `json:"proxyHTTP2,omitempty" yaml:"proxyHTTP2,omitempty" curl:"proxy-http2" help:"Use HTTP/2 with HTTPS proxy"`
	ProxyHTTP3             *bool            `json:"proxyHTTP3,omitempty" yaml:"proxyHTTP3,omitempty" curl:"proxy-http3" help:"Use HTTP/3 with HTTPS proxy"`
	ProxyInsecure          *bool            `json:"proxyInsecure,omitempty" yaml:"proxyInsecure,omitempty" curl:"proxy-insecure" help:"Skip HTTPS proxy cert verification"`
	ProxyKey               string           `json:"proxyKey,omitempty" yaml:"proxyKey,omitempty" curl:"proxy-key" help:"Private key for HTTPS proxy"`
	ProxyKeyType           ProxyKeyType     `json:"proxyKeyType,omitempty" yaml:"proxyKeyType,omitempty" curl:"proxy-key-type" help:"Private key file type for proxy" enum:"PEM,DER,ENG,PROV"`
	ProxyNegotiate         *bool            `json:"proxyNegotiate,omitempty" yaml:"proxyNegotiate,omitempty" curl:"proxy-negotiate" help:"HTTP Negotiate (SPNEGO) auth with the proxy"`
	ProxyNTLM              *bool            `json:"proxyNTLM,omitempty" yaml:"proxyNTLM,omitempty" curl:"proxy-ntlm" help:"NTLM authentication with the proxy"`
	ProxyPass              string           `json:"proxyPass,omitempty" yaml:"proxyPass,omitempty" curl:"proxy-pass" help:"Passphrase for private key for HTTPS proxy"`
	ProxyPinnedpubkey      string           `json:"proxyPinnedpubkey,omitempty" yaml:"proxyPinnedpubkey,omitempty" curl:"proxy-pinnedpubkey" help:"FILE/HASHES public key to verify proxy with"`
	ProxyServiceName       string           `json:"proxyServiceName,omitempty" yaml:"proxyServiceName,omitempty" curl:"proxy-service-name" help:"SPNEGO proxy service name"`
	ProxySSLAllowBeast     *bool            `json:"proxySSLAllowBeast,omitempty" yaml:"proxySSLAllowBeast,omitempty" curl:"proxy-ssl-allow-beast" help:"Allow this security flaw for HTTPS proxy"`
	ProxySSLAutoClientCert *bool            `json:"proxySSLAutoClientCert,omitempty" yaml:"proxySSLAutoClientCert,omitempty" curl:"proxy-ssl-auto-client-cert" help:"Auto client certificate for proxy"`
	ProxyTls13Ciphers      string           `json:"proxyTls13Ciphers,omitempty" yaml:"proxyTls13Ciphers,omitempty" curl:"proxy-tls13-ciphers" help:"TLS 1.3 proxy cipher suites"`
	ProxyTlsauthtype       ProxyTlsauthtype `json:"proxyTlsauthtype,omitempty" yaml:"proxyTlsauthtype,omitempty" curl:"proxy-tlsauthtype" help:"TLS authentication type for HTTPS proxy" enum:"SRP"`
	ProxyTlspassword       string           `json:"proxyTlspassword,omitempty" yaml:"proxyTlspassword,omitempty" curl:"proxy-tlspassword" help:"TLS password for HTTPS proxy"`
	ProxyTlsuser           string           `json:"proxyTlsuser,omitempty" yaml:"proxyTlsuser,omitempty" curl:"proxy-tlsuser" help:"TLS username for HTTPS proxy"`
	ProxyTLSV1             *bool            `json:"proxyTLSV1,omitempty" yaml:"proxyTLSV1,omitempty" curl:"proxy-tlsv1" help:"TLSv1 for HTTPS proxy"`
	ProxyUser              string           `json:"proxyUser,omitempty" yaml:"proxyUser,omitempty" curl:"proxy-user" help:"Proxy user and password"`
	Proxy10                string           `json:"proxy10,omitempty" yaml:"proxy10,omitempty" curl:"proxy1.0" help:"Use HTTP/1.0 proxy on given port"`
	Proxytunnel            *bool            `json:"proxytunnel,omitempty" yaml:"proxytunnel,omitempty" curl:"proxytunnel" help:"HTTP proxy tunnel (using CONNECT)"`
	Socks4                 string           `json:"socks4,omitempty" yaml:"socks4,omitempty" curl:"socks4" help:"SOCKS4 proxy on given host + port"`
	Socks4a                string           `json:"socks4a,omitempty" yaml:"socks4a,omitempty" curl:"socks4a" help:"SOCKS4a proxy on given host + port"`
	Socks5                 string           `json:"socks5,omitempty" yaml:"socks5,omitempty" curl:"socks5" help:"SOCKS5 proxy on given host + port"`
	Socks5Basic            *bool            `json:"socks5Basic,omitempty" yaml:"socks5Basic,omitempty" curl:"socks5-basic" help:"Username/password auth for SOCKS5 proxies"`
	Socks5Gssapi           *bool            `json:"socks5Gssapi,omitempty" yaml:"socks5Gssapi,omitempty" curl:"socks5-gssapi" help:"Enable GSS-API auth for SOCKS5 proxies"`
	Socks5GssapiNec        *bool            `json:"socks5GssapiNec,omitempty" yaml:"socks5GssapiNec,omitempty" curl:"socks5-gssapi-nec" help:"Compatibility with NEC SOCKS5 server"`
	Socks5GssapiService    string           `json:"socks5GssapiService,omitempty" yaml:"socks5GssapiService,omitempty" curl:"socks5-gssapi-service" help:"SOCKS5 proxy service name for GSS-API"`
	Socks5Hostname         string           `json:"socks5Hostname,omitempty" yaml:"socks5Hostname,omitempty" curl:"socks5-hostname" help:"SOCKS5 proxy, pass hostname to proxy"`
	SuppressConnectHeaders *bool            `json:"suppressConnectHeaders,omitempty" yaml:"suppressConnectHeaders,omitempty" curl:"suppress-connect-headers" help:"Suppress proxy CONNECT response headers"`
}
type RetryOptions struct {
	Retry            *int  `json:"retry,omitempty" yaml:"retry,omitempty" curl:"retry" help:"Retry request if transient problems occur"`
	RetryAllErrors   *bool `json:"retryAllErrors,omitempty" yaml:"retryAllErrors,omitempty" curl:"retry-all-errors" help:"Retry all errors (with --retry)"`
	RetryConnrefused *bool `json:"retryConnrefused,omitempty" yaml:"retryConnrefused,omitempty" curl:"retry-connrefused" help:"Retry on connection refused (with --retry)"`
	RetryDelay       *int  `json:"retryDelay,omitempty" yaml:"retryDelay,omitempty" curl:"retry-delay" help:"Wait time between retries"`
	RetryMaxTime     *int  `json:"retryMaxTime,omitempty" yaml:"retryMaxTime,omitempty" curl:"retry-max-time" help:"Retry only within this period"`
}
type SMTPOptions struct {
	MailAuth           string   `json:"mailAuth,omitempty" yaml:"mailAuth,omitempty" curl:"mail-auth" help:"Originator address of the original email"`
	MailFrom           string   `json:"mailFrom,omitempty" yaml:"mailFrom,omitempty" curl:"mail-from" help:"Mail from this address"`
	MailRcpt           []string `json:"mailRcpt,omitempty" yaml:"mailRcpt,omitempty" curl:"mail-rcpt" help:"Mail to this address"`
	MailRcptAllowfails *bool    `json:"mailRcptAllowfails,omitempty" yaml:"mailRcptAllowfails,omitempty" curl:"mail-rcpt-allowfails" help:"Allow RCPT TO command to fail"`
}
type SSHOptions struct {
	CompressedSSH *bool  `json:"compressedSSH,omitempty" yaml:"compressedSSH,omitempty" curl:"compressed-ssh" help:"Enable SSH compression"`
	Hostpubmd5    string `json:"hostpubmd5,omitempty" yaml:"hostpubmd5,omitempty" curl:"hostpubmd5" help:"Acceptable MD5 hash of host public key"`
	Hostpubsha256 string `json:"hostpubsha256,omitempty" yaml:"hostpubsha256,omitempty" curl:"hostpubsha256" help:"Acceptable SHA256 hash of host public key"`
	Knownhosts    string `json:"knownhosts,omitempty" yaml:"knownhosts,omitempty" curl:"knownhosts" help:"Specify knownhosts path"`
}
type TLSOptions struct {
	CANative            *bool         `json:"caNative,omitempty" yaml:"caNative,omitempty" curl:"ca-native" help:"Load CA certs from the OS"`
	Cacert              string        `json:"cacert,omitempty" yaml:"cacert,omitempty" curl:"cacert" help:"CA certificate to verify peer against"`
	Capath              string        `json:"capath,omitempty" yaml:"capath,omitempty" curl:"capath" help:"CA directory to verify peer against"`
	Cert                string        `json:"cert,omitempty" yaml:"cert,omitempty" curl:"cert" help:"Client certificate file and password"`
	CertStatus          *bool         `json:"certStatus,omitempty" yaml:"certStatus,omitempty" curl:"cert-status" help:"Verify server cert status OCSP-staple"`
	CertType            CertType      `json:"certType,omitempty" yaml:"certType,omitempty" curl:"cert-type" help:"Certificate type (DER/PEM/ENG/PROV/P12)" enum:"PEM,DER,P12,ENG,PROV"`
	Ciphers             string        `json:"ciphers,omitempty" yaml:"ciphers,omitempty" curl:"ciphers" help:"TLS 1.2 (1.1, 1.0) ciphers to use"`
	Crlfile             string        `json:"crlfile,omitempty" yaml:"crlfile,omitempty" curl:"crlfile" help:"Certificate Revocation list"`
	Curves              string        `json:"curves,omitempty" yaml:"curves,omitempty" curl:"curves" help:"(EC) TLS key exchange algorithms to request"`
	DohCertStatus       *bool         `json:"dohCertStatus,omitempty" yaml:"dohCertStatus,omitempty" curl:"doh-cert-status" help:"Verify DoH server cert status OCSP-staple"`
	DohInsecure         *bool         `json:"dohInsecure,omitempty" yaml:"dohInsecure,omitempty" curl:"doh-insecure" help:"Allow insecure DoH server connections"`
	Ech                 string        `json:"ech,omitempty" yaml:"ech,omitempty" curl:"ech" help:"Configure ECH"`
	Engine              string        `json:"engine,omitempty" yaml:"engine,omitempty" curl:"engine" help:"Crypto engine to use"`
	FTPSSLCcc           *bool         `json:"ftpSSLCcc,omitempty" yaml:"ftpSSLCcc,omitempty" curl:"ftp-ssl-ccc" help:"Send CCC after authenticating"`
	FTPSSLCccMode       FTPSSLCccMode `json:"ftpSSLCccMode,omitempty" yaml:"ftpSSLCccMode,omitempty" curl:"ftp-ssl-ccc-mode" help:"Set CCC mode" enum:"active,passive" default:"passive"`
	FTPSSLControl       *bool         `json:"ftpSSLControl,omitempty" yaml:"ftpSSLControl,omitempty" curl:"ftp-ssl-control" help:"Require TLS for login, clear for transfer"`
	InsecureSkipVerify  *bool         `json:"insecureSkipVerify,omitempty" yaml:"insecureSkipVerify,omitempty" curl:"insecure" help:"Allow insecure server connections"`
	KeyType             KeyType       `json:"keyType,omitempty" yaml:"keyType,omitempty" curl:"key-type" help:"Private key file type (DER/PEM/ENG)" enum:"PEM,DER,ENG,PROV"`
	NoAlpn              *bool         `json:"noAlpn,omitempty" yaml:"noAlpn,omitempty" curl:"no-alpn" help:"Disable the ALPN TLS extension"`
	NoSessionid         *bool         `json:"noSessionid,omitempty" yaml:"noSessionid,omitempty" curl:"no-sessionid" help:"Disable SSL session-ID reusing"`
	Pass                string        `json:"pass,omitempty" yaml:"pass,omitempty" curl:"pass" help:"Passphrase for the private key"`
	Pinnedpubkey        string        `json:"pinnedpubkey,omitempty" yaml:"pinnedpubkey,omitempty" curl:"pinnedpubkey" help:"Public key to verify peer against"`
	Sigalgs             string        `json:"sigalgs,omitempty" yaml:"sigalgs,omitempty" curl:"sigalgs" help:"TLS signature algorithms to use"`
	SSL                 *bool         `json:"ssl,omitempty" yaml:"ssl,omitempty" curl:"ssl" help:"Try enabling TLS"`
	SSLAllowBeast       *bool         `json:"sslAllowBeast,omitempty" yaml:"sslAllowBeast,omitempty" curl:"ssl-allow-beast" help:"Allow security flaw to improve interop"`
	SSLAutoClientCert   *bool         `json:"sslAutoClientCert,omitempty" yaml:"sslAutoClientCert,omitempty" curl:"ssl-auto-client-cert" help:"Use auto client certificate (Schannel)"`
	SSLNoRevoke         *bool         `json:"sslNoRevoke,omitempty" yaml:"sslNoRevoke,omitempty" curl:"ssl-no-revoke" help:"Disable cert revocation checks (Schannel)"`
	SSLReqd             *bool         `json:"sslReqd,omitempty" yaml:"sslReqd,omitempty" curl:"ssl-reqd" help:"Require SSL/TLS"`
	SSLRevokeBestEffort *bool         `json:"sslRevokeBestEffort,omitempty" yaml:"sslRevokeBestEffort,omitempty" curl:"ssl-revoke-best-effort" help:"Ignore missing cert CRL dist points"`
	SSLSessions         string        `json:"sslSessions,omitempty" yaml:"sslSessions,omitempty" curl:"ssl-sessions" help:"Load/save SSL session tickets from/to this file"`
	TLSEarlydata        *bool         `json:"tlsEarlydata,omitempty" yaml:"tlsEarlydata,omitempty" curl:"tls-earlydata" help:"Allow use of TLSv1.3 early data (0RTT)"`
	TLSMax              TLSMax        `json:"tlsMax,omitempty" yaml:"tlsMax,omitempty" curl:"tls-max" help:"Maximum allowed TLS version" enum:"default,1.0,1.1,1.2,1.3" default:"default"`
	Tls13Ciphers        string        `json:"tls13Ciphers,omitempty" yaml:"tls13Ciphers,omitempty" curl:"tls13-ciphers" help:"TLS 1.3 cipher suites to use"`
	Tlsauthtype         Tlsauthtype   `json:"tlsauthtype,omitempty" yaml:"tlsauthtype,omitempty" curl:"tlsauthtype" help:"TLS authentication type" enum:"SRP"`
	Tlspassword         string        `json:"tlspassword,omitempty" yaml:"tlspassword,omitempty" curl:"tlspassword" help:"TLS password"`
	Tlsuser             string        `json:"tlsuser,omitempty" yaml:"tlsuser,omitempty" curl:"tlsuser" help:"TLS username"`
	TLSV1               *bool         `json:"tlsv1,omitempty" yaml:"tlsv1,omitempty" curl:"tlsv1" help:"TLSv1.0 or greater"`
	TLSV10              *bool         `json:"tlsv10,omitempty" yaml:"tlsv10,omitempty" curl:"tlsv1.0" help:"TLSv1.0 or greater"`
	TLSV11              *bool         `json:"tlsv11,omitempty" yaml:"tlsv11,omitempty" curl:"tlsv1.1" help:"TLSv1.1 or greater"`
	TLSV12              *bool         `json:"tlsv12,omitempty" yaml:"tlsv12,omitempty" curl:"tlsv1.2" help:"TLSv1.2 or greater"`
	TLSV13              *bool         `json:"tlsv13,omitempty" yaml:"tlsv13,omitempty" curl:"tlsv1.3" help:"TLSv1.3 or greater"`
}
type TransferOptions struct {
	Append                *bool    `json:"append,omitempty" yaml:"append,omitempty" curl:"append" help:"Append to target file when uploading"`
	CreateFileMode        string   `json:"createFileMode,omitempty" yaml:"createFileMode,omitempty" curl:"create-file-mode" help:"File mode for created files"`
	Crlf                  *bool    `json:"crlf,omitempty" yaml:"crlf,omitempty" curl:"crlf" help:"Convert LF to CRLF in upload"`
	Data                  []string `json:"data,omitempty" yaml:"data,omitempty" curl:"data" help:"Post data"`
	DisallowUsernameInURL *bool    `json:"disallowUsernameInURL,omitempty" yaml:"disallowUsernameInURL,omitempty" curl:"disallow-username-in-url" help:"Disallow username in URL"`
	EgdFile               string   `json:"egdFile,omitempty" yaml:"egdFile,omitempty" curl:"egd-file" help:"EGD socket path for random data"`
	FalseStart            *bool    `json:"falseStart,omitempty" yaml:"falseStart,omitempty" curl:"false-start" help:"Enable TLS False Start"`
	Form                  []string `json:"form,omitempty" yaml:"form,omitempty" curl:"form" help:"Specify multipart MIME data"`
	FormEscape            *bool    `json:"formEscape,omitempty" yaml:"formEscape,omitempty" curl:"form-escape" help:"Escape form fields using backslash"`
	FormString            []string `json:"formString,omitempty" yaml:"formString,omitempty" curl:"form-string" help:"Specify multipart MIME data"`
	FTPCreateDirs         *bool    `json:"ftpCreateDirs,omitempty" yaml:"ftpCreateDirs,omitempty" curl:"ftp-create-dirs" help:"Create the remote dirs if not present"`
	Head                  *bool    `json:"head,omitempty" yaml:"head,omitempty" curl:"head" help:"Show document info only"`
	Header                []string `json:"header,omitempty" yaml:"header,omitempty" curl:"header" help:"Pass custom header(s) to server"`
	IgnoreContentLength   *bool    `json:"ignoreContentLength,omitempty" yaml:"ignoreContentLength,omitempty" curl:"ignore-content-length" help:"Ignore the size of the remote resource"`
	IpfsGateway           string   `json:"ipfsGateway,omitempty" yaml:"ipfsGateway,omitempty" curl:"ipfs-gateway" help:"Gateway for IPFS"`
	ListOnly              *bool    `json:"listOnly,omitempty" yaml:"listOnly,omitempty" curl:"list-only" help:"List only mode"`
	Metalink              *bool    `json:"metalink,omitempty" yaml:"metalink,omitempty" curl:"metalink" help:"Process given URLs as metalink XML file"`
	NoBuffer              *bool    `json:"noBuffer,omitempty" yaml:"noBuffer,omitempty" curl:"no-buffer" help:"Disable buffering of the output stream"`
	PathAsIs              *bool    `json:"pathAsIs,omitempty" yaml:"pathAsIs,omitempty" curl:"path-as-is" help:"Do not squash .. sequences in URL path"`
	Quote                 []string `json:"quote,omitempty" yaml:"quote,omitempty" curl:"quote" help:"Send command(s) to server before transfer"`
	RandomFile            string   `json:"randomFile,omitempty" yaml:"randomFile,omitempty" curl:"random-file" help:"File for reading random data from"`
	Range                 string   `json:"range,omitempty" yaml:"range,omitempty" curl:"range" help:"Retrieve only the bytes within RANGE"`
	Sslv2                 *bool    `json:"sslv2,omitempty" yaml:"sslv2,omitempty" curl:"sslv2" help:"SSLv2"`
	Sslv3                 *bool    `json:"sslv3,omitempty" yaml:"sslv3,omitempty" curl:"sslv3" help:"SSLv3"`
	TelnetOption          []string `json:"telnetOption,omitempty" yaml:"telnetOption,omitempty" curl:"telnet-option" help:"Set telnet option"`
	TFTPBlksize           string   `json:"tftpBlksize,omitempty" yaml:"tftpBlksize,omitempty" curl:"tftp-blksize" help:"Set TFTP BLKSIZE option"`
	TFTPNoOptions         *bool    `json:"tftpNoOptions,omitempty" yaml:"tftpNoOptions,omitempty" curl:"tftp-no-options" help:"Do not send any TFTP options"`
	TimeCond              string   `json:"timeCond,omitempty" yaml:"timeCond,omitempty" curl:"time-cond" help:"Transfer based on a time condition"`
	UploadFile            string   `json:"uploadFile,omitempty" yaml:"uploadFile,omitempty" curl:"upload-file" help:"Transfer local FILE to destination"`
	UploadFlags           string   `json:"uploadFlags,omitempty" yaml:"uploadFlags,omitempty" curl:"upload-flags" help:"IMAP upload behavior"`
	URLQuery              []string `json:"urlQuery,omitempty" yaml:"urlQuery,omitempty" curl:"url-query" help:"Add a URL query part"`
	UseAscii              *bool    `json:"useAscii,omitempty" yaml:"useAscii,omitempty" curl:"use-ascii" help:"Use ASCII/text transfer"`
}
type Options struct {
	Executable                string              `json:"-" yaml:"-"`
	AllowLocalFiles           bool                `json:"-" yaml:"-"`
	AllowCredentialForwarding bool                `json:"-" yaml:"-"`
	MaxBodyBytes              int64               `json:"-" yaml:"-"`
	Timeout                   string              `json:"timeout,omitempty" yaml:"timeout,omitempty" curl:"max-time"`
	Auth                      *AuthOptions        `json:"auth,omitempty" yaml:"auth,omitempty"`
	Connection                *ConnectionOptions  `json:"connection,omitempty" yaml:"connection,omitempty"`
	Diagnostics               *DiagnosticsOptions `json:"diagnostics,omitempty" yaml:"diagnostics,omitempty"`
	DNS                       *DNSOptions         `json:"dns,omitempty" yaml:"dns,omitempty"`
	FTP                       *FTPOptions         `json:"ftp,omitempty" yaml:"ftp,omitempty"`
	HTTP                      *HTTPOptions        `json:"http,omitempty" yaml:"http,omitempty"`
	Proxy                     *ProxyOptions       `json:"proxy,omitempty" yaml:"proxy,omitempty"`
	Retry                     *RetryOptions       `json:"retry,omitempty" yaml:"retry,omitempty"`
	SMTP                      *SMTPOptions        `json:"smtp,omitempty" yaml:"smtp,omitempty"`
	SSH                       *SSHOptions         `json:"ssh,omitempty" yaml:"ssh,omitempty"`
	TLS                       *TLSOptions         `json:"tls,omitempty" yaml:"tls,omitempty"`
	Transfer                  *TransferOptions    `json:"transfer,omitempty" yaml:"transfer,omitempty"`
}
type Request struct {
	URL         string              `json:"url" yaml:"url" help:"Target URL"`
	Method      string              `json:"method,omitempty" yaml:"method,omitempty" help:"Request method or FTP directory traversal method"`
	FTPCommand  string              `json:"ftpCommand,omitempty" yaml:"ftpCommand,omitempty" help:"Custom FTP command"`
	Username    string              `json:"username,omitempty" yaml:"username,omitempty" help:"Username"`
	Password    string              `json:"password,omitempty" yaml:"password,omitempty" help:"Password"`
	PrivateKey  string              `json:"privateKey,omitempty" yaml:"privateKey,omitempty" help:"Private key file"`
	Timeout     string              `json:"timeout,omitempty" yaml:"timeout,omitempty" help:"Maximum transfer duration"`
	Headers     map[string]string   `json:"headers,omitempty" yaml:"headers,omitempty" help:"Request headers"`
	Body        string              `json:"body,omitempty" yaml:"body,omitempty" help:"Request body"`
	Upload      io.Reader           `json:"-" yaml:"-"`
	Output      io.Writer           `json:"-" yaml:"-"`
	Auth        *AuthOptions        `json:"auth,omitempty" yaml:"auth,omitempty"`
	Connection  *ConnectionOptions  `json:"connection,omitempty" yaml:"connection,omitempty"`
	Diagnostics *DiagnosticsOptions `json:"diagnostics,omitempty" yaml:"diagnostics,omitempty"`
	DNS         *DNSOptions         `json:"dns,omitempty" yaml:"dns,omitempty"`
	FTP         *FTPOptions         `json:"ftp,omitempty" yaml:"ftp,omitempty"`
	HTTP        *HTTPOptions        `json:"http,omitempty" yaml:"http,omitempty"`
	Proxy       *ProxyOptions       `json:"proxy,omitempty" yaml:"proxy,omitempty"`
	Retry       *RetryOptions       `json:"retry,omitempty" yaml:"retry,omitempty"`
	SMTP        *SMTPOptions        `json:"smtp,omitempty" yaml:"smtp,omitempty"`
	SSH         *SSHOptions         `json:"ssh,omitempty" yaml:"ssh,omitempty"`
	TLS         *TLSOptions         `json:"tls,omitempty" yaml:"tls,omitempty"`
	Transfer    *TransferOptions    `json:"transfer,omitempty" yaml:"transfer,omitempty"`
}
