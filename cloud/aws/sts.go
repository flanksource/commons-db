package aws

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	commonshttp "github.com/flanksource/commons/http"
	"github.com/flanksource/commons/http/middlewares/awssigv4"

	"github.com/flanksource/commons-db/cloud/internal/endpoint"
)

const stsAPIVersion = "2011-06-15"

var regionName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// STS is the Security Token Service client (query protocol).
type STS struct{ svc *service }

// STS returns the STS client. STS is global in the commons sense: the same
// region-scoped endpoint serves it.
func (s *Session) STS() *STS { return &STS{svc: s.newService("sts", "sts", "sts")} }

// CallerIdentity is the principal the credentials resolve to.
type CallerIdentity struct {
	Account string `xml:"Account"`
	ARN     string `xml:"Arn"`
	UserID  string `xml:"UserId"`
}

type getCallerIdentityResponse struct {
	Result CallerIdentity `xml:"GetCallerIdentityResult"`
}

// GetCallerIdentity returns the account, ARN and user id of the signing principal.
func (c *STS) GetCallerIdentity(ctx context.Context) (*CallerIdentity, error) {
	var out getCallerIdentityResponse
	if err := c.svc.queryCall(ctx, stsAPIVersion, "GetCallerIdentity", nil, &out); err != nil {
		return nil, err
	}
	return &out.Result, nil
}

// WebIdentityToken is an OIDC token that says which AWS principal this is.
type WebIdentityToken struct {
	Value   string    `xml:"WebIdentityToken"`
	Expires time.Time `xml:"Expiration"`
}

// GetWebIdentityToken gives a token for an audience outside of AWS, signed by the
// issuer of the account, which needs outbound web identity federation. It lasts five
// minutes. The global endpoint does not have it.
func (c *STS) GetWebIdentityToken(ctx context.Context, audience string) (*WebIdentityToken, error) {
	if audience == "" {
		return nil, errors.New("aws sts GetWebIdentityToken: a token needs an audience")
	}
	var out struct {
		Token WebIdentityToken `xml:"GetWebIdentityTokenResult"`
	}
	params := url.Values{"Audience.member.1": {audience}, "SigningAlgorithm": {"RS256"}}
	if err := c.svc.queryCall(ctx, stsAPIVersion, "GetWebIdentityToken", params, &out); err != nil {
		return nil, err
	}
	if out.Token.Value == "" {
		return nil, errors.New("aws sts GetWebIdentityToken: the response has no token")
	}
	return &out.Token, nil
}

// PrincipalKind is what sort of principal an ARN names.
type PrincipalKind string

const (
	PrincipalRoot          PrincipalKind = "root"
	PrincipalUser          PrincipalKind = "user"
	PrincipalAssumedRole   PrincipalKind = "assumed-role"
	PrincipalFederatedUser PrincipalKind = "federated-user"
)

// Principal is who a CallerIdentity's ARN names.
type Principal struct {
	Kind PrincipalKind
	// Name is that of the user or the role, without its path.
	Name string
	// Session is the session name of an assumed role. Whoever assumed the role chose
	// it, so it proves nothing unless the role's trust policy pins it.
	Session string
}

// Principal reads the kind and name from the ARN.
func (i CallerIdentity) Principal() (Principal, error) {
	parts := strings.SplitN(i.ARN, ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || parts[2] != "iam" && parts[2] != "sts" {
		return Principal{}, fmt.Errorf("aws sts: %q is not the ARN of a principal", i.ARN)
	}
	kind, name, _ := strings.Cut(parts[5], "/")
	last := name[strings.LastIndex(name, "/")+1:]
	role, session, _ := strings.Cut(name, "/")
	switch {
	case parts[2] == "iam" && parts[5] == string(PrincipalRoot):
		return Principal{Kind: PrincipalRoot}, nil
	case parts[2] == "iam" && kind == string(PrincipalUser) && last != "":
		return Principal{Kind: PrincipalUser, Name: last}, nil
	case parts[2] == "sts" && kind == string(PrincipalFederatedUser) && name != "":
		return Principal{Kind: PrincipalFederatedUser, Name: name}, nil
	case parts[2] == "sts" && kind == string(PrincipalAssumedRole) && role != "" && session != "" && !strings.Contains(session, "/"):
		return Principal{Kind: PrincipalAssumedRole, Name: role, Session: session}, nil
	}
	return Principal{}, fmt.Errorf("aws sts: %q names no kind of principal that is known", i.ARN)
}

// WebIdentityOptions say which role to assume with an OIDC token.
type WebIdentityOptions struct {
	Region  string
	RoleARN string
	// SessionName shows up in CloudTrail and in the caller's ARN.
	SessionName string
	// Token returns a token of an issuer that the role trusts. It is asked again
	// each time credentials are.
	Token func(context.Context) (string, error)
	// Duration is an hour when it is zero.
	Duration time.Duration
	// Endpoint overrides the regional STS endpoint.
	Endpoint string
}

// NewWebIdentityProvider gives the credentials of a role in exchange for an OIDC
// token, so that nothing in AWS has to be stored. Unlike the provider in commons,
// it takes the token from a function and not a file. Credentials are cached until
// shortly before they expire.
func NewWebIdentityProvider(options WebIdentityOptions) (awssigv4.CredentialsProvider, error) {
	if options.Region == "" || options.RoleARN == "" || options.SessionName == "" || options.Token == nil {
		return nil, errors.New("aws sts: a web identity needs a region, a role, a session name and a token")
	}
	// It becomes part of the host that the token goes to.
	if !regionName.MatchString(options.Region) {
		return nil, fmt.Errorf("aws sts: invalid region %q", options.Region)
	}
	if options.Endpoint != "" && !endpoint.Secure(options.Endpoint) {
		return nil, fmt.Errorf("aws sts: invalid endpoint %q: want an https URL", endpoint.Redact(options.Endpoint))
	}
	base, err := normalizeEndpoint(options.Endpoint)
	if err != nil {
		return nil, err
	}
	session := Session{options: SessionOptions{Region: options.Region}, serviceEndpoints: map[string]string{ServiceSTS: base}}
	// The token is the proof, and the request is not signed.
	client := commonshttp.NewClient().RetryStrategy(awsRetryStrategy()).RedirectPolicy(0)
	if _, err := client.TLSConfig(commonshttp.TLSConfig{}); err != nil {
		return nil, fmt.Errorf("aws sts: configuring TLS: %w", err)
	}
	svc := &service{name: "sts", baseURL: session.serviceURL(ServiceSTS, "sts"), client: client}
	return awssigv4.NewCredentialsCache(awssigv4.CredentialsProviderFunc(func(ctx context.Context) (awssigv4.Credentials, error) {
		return svc.assumeWithWebIdentity(ctx, options)
	})), nil
}

func (s *service) assumeWithWebIdentity(ctx context.Context, options WebIdentityOptions) (awssigv4.Credentials, error) {
	token, err := options.Token(ctx)
	if err != nil {
		return awssigv4.Credentials{}, fmt.Errorf("aws sts AssumeRoleWithWebIdentity: getting a token: %w", err)
	}
	params := url.Values{"RoleArn": {options.RoleARN}, "RoleSessionName": {options.SessionName}, "WebIdentityToken": {token}}
	if options.Duration != 0 {
		params.Set("DurationSeconds", fmt.Sprint(int(options.Duration.Seconds())))
	}
	var out struct {
		Credentials struct {
			AccessKeyID     string    `xml:"AccessKeyId"`
			SecretAccessKey string    `xml:"SecretAccessKey"`
			SessionToken    string    `xml:"SessionToken"`
			Expiration      time.Time `xml:"Expiration"`
		} `xml:"AssumeRoleWithWebIdentityResult>Credentials"`
	}
	if err := s.queryCall(ctx, stsAPIVersion, "AssumeRoleWithWebIdentity", params, &out); err != nil {
		return awssigv4.Credentials{}, err
	}
	got := out.Credentials
	if got.AccessKeyID == "" || got.SecretAccessKey == "" || got.SessionToken == "" || got.Expiration.IsZero() {
		return awssigv4.Credentials{}, errors.New("aws sts AssumeRoleWithWebIdentity: the response has no credentials that expire")
	}
	return awssigv4.Credentials{AccessKeyID: got.AccessKeyID, SecretAccessKey: got.SecretAccessKey, SessionToken: got.SessionToken, Expires: got.Expiration}, nil
}
