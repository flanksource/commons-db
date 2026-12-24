package temporary

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/flanksource/commons-db/connection"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

// builtIn are the limits each issuer sets. The last three always give about an
// hour, whatever is asked.
var builtIn = map[string]minting{
	models.ConnectionTypeAWS:        {min: 15 * time.Minute, max: 12 * time.Hour, mint: mintAWS},
	models.ConnectionTypeKubernetes: {min: 10 * time.Minute, max: 24 * time.Hour, mint: mintKubernetes},
	models.ConnectionTypeGithub:     {min: time.Hour, max: time.Hour, mint: mintGithub},
	models.ConnectionTypeAzure:      {min: time.Hour, max: time.Hour, mint: mintAzure},
	models.ConnectionTypeGCP:        {min: time.Hour, max: time.Hour, mint: mintGCP},
}

func decodeScope[S any](raw json.RawMessage) (S, error) {
	var scope S
	if len(raw) == 0 {
		return scope, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&scope); err != nil {
		return scope, fmt.Errorf("scope: %w", err)
	}
	return scope, nil
}

func mintAWS(ctx dbcontext.Context, stored *models.Connection, ttl time.Duration, raw json.RawMessage) (*Credential, error) {
	scope, err := decodeScope[struct {
		Role string `json:"role"`
	}](raw)
	if err != nil {
		return nil, err
	}
	var aws connection.AWSConnection
	aws.FromModel(*stored)
	aws.SessionToken = types.EnvVar{ValueStatic: stored.Properties["sessionToken"]}
	minted, region, err := aws.AssumeTemporary(ctx, scope.Role, ttl)
	if err != nil {
		return nil, err
	}
	return &Credential{ExpiresAt: minted.Expires, Connection: &models.Connection{Username: minted.AccessKeyID, Password: minted.SecretAccessKey, URL: stored.URL,
		InsecureTLS: stored.InsecureTLS, Properties: types.JSONStringMap{"region": region, "sessionToken": minted.SessionToken}}}, nil
}

func mintKubernetes(ctx dbcontext.Context, stored *models.Connection, ttl time.Duration, raw json.RawMessage) (*Credential, error) {
	scope, err := decodeScope[struct {
		ServiceAccount string `json:"serviceAccount"`
		Namespace      string `json:"namespace"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if scope.ServiceAccount == "" || scope.Namespace == "" {
		return nil, fmt.Errorf("a temporary kubernetes credential is a service account's: set scope.serviceAccount and scope.namespace")
	}
	cluster := connection.KubernetesConnection{KubeconfigConnection: connection.KubeconfigConnection{
		Kubeconfig: &types.EnvVar{ValueStatic: stored.Certificate}, Kubecontext: stored.Properties[dbcontext.KubeContextProperty],
		KubeconfigPath: stored.Properties[dbcontext.KubeconfigProperty]}}
	kubeconfig, expires, err := cluster.ServiceAccountKubeconfig(ctx, connection.ServiceAccountToken{Namespace: scope.Namespace, ServiceAccount: scope.ServiceAccount, TTL: ttl})
	if err != nil {
		return nil, err
	}
	return &Credential{ExpiresAt: expires, Connection: &models.Connection{Certificate: string(kubeconfig),
		Properties: types.JSONStringMap{dbcontext.KubeNamespaceProperty: scope.Namespace}}}, nil
}

func mintGithub(ctx dbcontext.Context, stored *models.Connection, _ time.Duration, raw json.RawMessage) (*Credential, error) {
	scope, err := decodeScope[git.InstallationTokenOptions](raw)
	if err != nil {
		return nil, err
	}
	token, err := git.NewInstallationToken(ctx, *stored, scope)
	if err != nil {
		return nil, err
	}
	return &Credential{ExpiresAt: token.ExpiresAt, release: token.Revoke,
		Connection: &models.Connection{Password: token.Token, URL: stored.URL, InsecureTLS: stored.InsecureTLS}}, nil
}

func mintAzure(ctx dbcontext.Context, stored *models.Connection, _ time.Duration, raw json.RawMessage) (*Credential, error) {
	scope, err := decodeScope[struct {
		Scope string `json:"scope"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if scope.Scope == "" {
		scope.Scope = "https://management.azure.com/.default"
	}
	var azure connection.AzureConnection
	azure.FromModel(*stored)
	source, err := azure.Credential(connection.AzureCredentialOptions{})
	if err != nil {
		return nil, err
	}
	token, err := source.Token(ctx, scope.Scope)
	if err != nil {
		return nil, err
	}
	return &Credential{ExpiresAt: token.Expiry, Connection: &models.Connection{Password: token.AccessToken}}, nil
}

func mintGCP(ctx dbcontext.Context, stored *models.Connection, _ time.Duration, raw json.RawMessage) (*Credential, error) {
	scope, err := decodeScope[struct {
		Scopes []string `json:"scopes"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if len(scope.Scopes) == 0 {
		scope.Scopes = []string{"https://www.googleapis.com/auth/cloud-platform"}
	}
	var gcp connection.GCPConnection
	gcp.FromModel(*stored)
	source, err := gcp.TokenSource(ctx, scope.Scopes...)
	if err != nil {
		return nil, err
	}
	token, err := source.Token()
	if err != nil {
		return nil, err
	}
	return &Credential{ExpiresAt: token.Expiry, Connection: &models.Connection{Password: token.AccessToken, URL: stored.URL}}, nil
}
