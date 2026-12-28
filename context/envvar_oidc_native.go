//go:build !wasm

package context

import (
	"cmp"
	gocontext "context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/commons/http/middlewares/awssigv4"
	"github.com/flanksource/commons/http/middlewares/azuread"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/oauth2"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
	"github.com/flanksource/commons-db/cloud/azure"
	"github.com/flanksource/commons-db/cloud/gcp"
	"github.com/flanksource/commons-db/cloud/spiffe"
	"github.com/flanksource/commons-db/secret/keeper/oidcissuer"
	"github.com/flanksource/commons-db/types"
)

const (
	azureExchangeAudience = "api://AzureADTokenExchange"
	largestTokenFile      = 64 << 10
)

// oidcSTSEndpoint is that of the region, but for tests.
var oidcSTSEndpoint string

func exchangeOIDCToken(ctx Context, namespace string, source types.OIDCSource) (string, time.Time, error) {
	if source.Exchange != nil {
		return exchangeAnywhere(ctx, namespace, source)
	}
	var token *oauth2.Token
	var err error
	if source.GCP != nil {
		token, err = exchangeForGoogle(ctx, namespace, source)
	} else {
		token, err = exchangeForEntra(ctx, namespace, source)
	}
	if err != nil {
		return "", time.Time{}, err
	}
	return token.AccessToken, token.Expiry, nil
}

func exchangeAnywhere(ctx Context, namespace string, source types.OIDCSource) (string, time.Time, error) {
	target := source.Exchange
	var secret string
	if ref := target.ClientSecretRef; ref != nil {
		var err error
		if secret, err = GetSecretFromCache(ctx, namespace, ref.Name, ref.Key); err != nil {
			return "", time.Time{}, err
		}
		if secret == "" {
			return "", time.Time{}, fmt.Errorf("client secret %s/%s has nothing in %s", namespace, ref.Name, ref.Key)
		}
	}
	issuer, err := oidcissuer.New(oidcissuer.Options{
		Issuer: cmp.Or(target.Issuer, target.TokenURL), TokenURL: target.TokenURL, ClientID: target.ClientID, ClientSecret: secret,
		Scopes: target.Scopes, Exchange: subjectTokenOf(ctx, namespace, source.Identity, ""),
	})
	if err != nil {
		return "", time.Time{}, err
	}
	token, err := issuer.AccessToken(ctx, target.Audience)
	if err != nil {
		return "", time.Time{}, err
	}
	return token.Value, token.ExpiresAt, nil
}

func exchangeForGoogle(ctx Context, namespace string, source types.OIDCSource) (*oauth2.Token, error) {
	scopes := source.GCP.Scopes
	if len(scopes) == 0 {
		scopes = []string{gcp.ScopeCloudPlatform}
	}
	if source.PlatformToken() {
		metadata, err := gcp.NewMetadata("")
		if err != nil {
			return nil, err
		}
		return metadata.AccessToken(ctx, scopes)
	}
	tokens, err := gcp.WorkloadIdentityTokenSource(ctx, gcp.WorkloadIdentityOptions{
		Provider: source.GCP.Provider, ServiceAccount: source.GCP.ServiceAccount, Scopes: scopes,
		Token: subjectTokenOf(ctx, namespace, source.Identity, "https://iam.googleapis.com/"+source.GCP.Provider),
	})
	if err != nil {
		return nil, err
	}
	return tokens.Token()
}

func exchangeForEntra(ctx Context, namespace string, source types.OIDCSource) (*oauth2.Token, error) {
	if source.PlatformToken() {
		return azurePlatformToken(ctx, source.Identity.Azure.ClientID, source.Azure.Scope)
	}
	return azure.WorkloadIdentity{
		TenantID: source.Azure.TenantID, ClientID: source.Azure.ClientID, Authority: source.Azure.Authority,
		Assertion: subjectTokenOf(ctx, namespace, source.Identity, azureExchangeAudience),
	}.Token(ctx, source.Azure.Scope)
}

// subjectTokenOf gives the token to exchange, for an audience that the target has a
// default for.
func subjectTokenOf(ctx Context, namespace string, identity types.OIDCIdentity, audience string) func(gocontext.Context) (string, error) {
	audience = cmp.Or(identity.Audience, audience)
	return func(gocontext.Context) (string, error) {
		switch {
		case identity.TokenFile() != "":
			return readOIDCTokenFile(ctx, identity.TokenFile())
		case identity.ServiceAccount != nil:
			token, _, err := requestServiceAccountToken(ctx, serviceAccountTokenRequest{Namespace: namespace, Name: identity.ServiceAccount.Name, Audiences: []string{audience}})
			return token, err
		case identity.EKSPodIdentity != nil:
			return eksPodIdentityToken(ctx, identity.EKSPodIdentity.Region, audience)
		case identity.EC2Instance != nil:
			return ec2InstanceToken(ctx, identity.EC2Instance.Region, audience)
		case identity.SPIFFE != nil:
			return spiffe.Token(ctx, spiffe.TokenOptions{Socket: identity.SPIFFE.Socket, ID: identity.SPIFFE.ID, Audience: audience})
		case identity.GCP != nil:
			metadata, err := gcp.NewMetadata("")
			if err != nil {
				return "", err
			}
			return metadata.InstanceToken(ctx, audience)
		case identity.Azure != nil:
			token, err := azurePlatformToken(ctx, identity.Azure.ClientID, strings.TrimSuffix(audience, "/.default")+"/.default")
			if err != nil {
				return "", err
			}
			return token.AccessToken, nil
		}
		return "", errors.New("oidc: no identity")
	}
}

// eksPodIdentityToken only takes the credentials of the pod identity agent, and not
// whatever else the default chain finds.
func eksPodIdentityToken(ctx Context, region, audience string) (string, error) {
	if region = awsRegion(region); region == "" {
		return "", errors.New("eks pod identity: want a region, or AWS_REGION")
	}
	return awsWebIdentityToken(ctx, region, audience, awssigv4.NewContainerProvider(awssigv4.ContainerOptions{}))
}

// ec2InstanceToken only takes the credentials of the instance, by IMDSv2.
func ec2InstanceToken(ctx Context, region, audience string) (string, error) {
	if region = awsRegion(region); region == "" {
		metadata, err := cloudaws.NewMetadata("")
		if err != nil {
			return "", err
		}
		instance, err := metadata.Instance(ctx)
		if err != nil {
			return "", err
		}
		region = instance.Region
	}
	return awsWebIdentityToken(ctx, region, audience, awssigv4.NewIMDSProvider(awssigv4.IMDSOptions{}))
}

func awsRegion(region string) string {
	return cmp.Or(region, os.Getenv("AWS_REGION"), os.Getenv("AWS_DEFAULT_REGION"))
}

func awsWebIdentityToken(ctx Context, region, audience string, credentials awssigv4.CredentialsProvider) (string, error) {
	options := cloudaws.SessionOptions{Region: region, Credentials: credentials}
	if oidcSTSEndpoint != "" {
		options.ServiceEndpoints = map[string]string{cloudaws.ServiceSTS: oidcSTSEndpoint}
	}
	session, err := cloudaws.NewSession(options)
	if err != nil {
		return "", err
	}
	token, err := session.STS().GetWebIdentityToken(ctx, audience)
	if err != nil {
		return "", err
	}
	return token.Value, nil
}

// azurePlatformToken is of the workload identity when AKS gave this pod one, and of
// the managed identity otherwise.
func azurePlatformToken(ctx Context, clientID, scope string) (*oauth2.Token, error) {
	if os.Getenv("AZURE_FEDERATED_TOKEN_FILE") == "" {
		return azuread.ManagedIdentity{ClientID: cmp.Or(clientID, os.Getenv("AZURE_CLIENT_ID"))}.Token(ctx, scope)
	}
	credential, err := azuread.WorkloadIdentityFromEnv()
	if err != nil {
		return nil, err
	}
	credential.ClientID = cmp.Or(clientID, credential.ClientID)
	return credential.Token(ctx, scope)
}

// readOIDCTokenFile reads a JWT from one of the directories that tokens can be in,
// and says nothing about the content of a file that is something else.
func readOIDCTokenFile(ctx Context, name string) (string, error) {
	dirs := oidcTokenDirs(ctx)
	if !filepath.IsAbs(name) {
		return "", fmt.Errorf("token file %q is not an absolute path", name)
	}
	real, err := filepath.EvalSymlinks(name)
	if err != nil || !withinAny(real, strings.Split(dirs, ",")) {
		// Not which of the two, since that would say what files there are.
		return "", fmt.Errorf("token file %q is not there, or not in %s (property %s)", name, dirs, oidcTokenDirsProperty)
	}
	file, err := os.Open(real)
	if err != nil {
		return "", fmt.Errorf("token file %q: %w", name, err)
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, largestTokenFile))
	if err != nil {
		return "", fmt.Errorf("token file %q: %w", name, err)
	}
	token := strings.TrimSpace(string(data))
	if _, _, err := jwt.NewParser().ParseUnverified(token, jwt.MapClaims{}); err != nil {
		return "", fmt.Errorf("token file %q has no JWT", name)
	}
	return token, nil
}

func withinAny(name string, dirs []string) bool {
	for _, dir := range dirs {
		dir = strings.TrimSpace(dir)
		if !filepath.IsAbs(dir) {
			continue
		}
		// A directory that is not there has no tokens.
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			continue
		}
		if relative, err := filepath.Rel(real, name); err == nil && filepath.IsLocal(relative) {
			return true
		}
	}
	return false
}
