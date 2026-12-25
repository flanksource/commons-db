//go:build !wasm

package connection

import (
	gocontext "context"
	"fmt"
	"time"

	"github.com/flanksource/commons/http/middlewares/awssigv4"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/flanksource/commons-db/context"
)

// AssumeTemporary assumes role for duration with the connection's credentials,
// and returns the new ones with their region. An empty role is the one the
// connection assumes itself; a different one is assumed from it.
//
// NOTE: Must be run on a populated AWSConnection.
func (t *AWSConnection) AssumeTemporary(ctx gocontext.Context, role string, duration time.Duration) (awssigv4.Credentials, string, error) {
	base := *t
	if role == "" || role == t.AssumeRole {
		role, base.AssumeRole = t.AssumeRole, ""
	}
	if role == "" {
		return awssigv4.Credentials{}, "", fmt.Errorf("a temporary aws credential needs a role: set scope.role, or assumeRole on the connection")
	}
	resolved, err := base.resolveCredentials(ctx)
	if err != nil {
		return awssigv4.Credentials{}, "", err
	}
	options := base.assumeRoleOptions(resolved.Region, resolved.Provider)
	options.RoleARN, options.Duration = role, duration
	minted, err := awssigv4.NewAssumeRoleProvider(options).Retrieve(ctx)
	if err != nil {
		return awssigv4.Credentials{}, "", fmt.Errorf("assume role %s: %w", role, err)
	}
	return minted, resolved.Region, nil
}

// ServiceAccountToken is who a temporary Kubernetes credential acts as.
type ServiceAccountToken struct {
	Namespace, ServiceAccount string
	TTL                       time.Duration
}

// ServiceAccountKubeconfig is a kubeconfig for the connection's cluster that
// holds only a new token of request's service account, and when the token
// expires, which the cluster may choose to be sooner than asked.
func (t KubernetesConnection) ServiceAccountKubeconfig(ctx context.Context, request ServiceAccountToken) ([]byte, time.Time, error) {
	config, err := t.RESTConfig(ctx, true)
	if err != nil {
		return nil, time.Time{}, err
	}
	if config == nil {
		return nil, time.Time{}, fmt.Errorf("the kubernetes connection names no cluster")
	}
	api, err := KubernetesAPI(ctx, config)
	if err != nil {
		return nil, time.Time{}, err
	}
	seconds := int64(request.TTL.Seconds())
	var token authenticationv1.TokenRequest
	if err := api.Create(ctx, authenticationv1.TokenRequest{
		TypeMeta: metav1.TypeMeta{APIVersion: "authentication.k8s.io/v1", Kind: "TokenRequest"},
		Spec:     authenticationv1.TokenRequestSpec{ExpirationSeconds: &seconds},
	}, &token, "api", "v1", "namespaces", request.Namespace, "serviceaccounts", request.ServiceAccount, "token"); err != nil {
		return nil, time.Time{}, fmt.Errorf("request a token for service account %s/%s: %w", request.Namespace, request.ServiceAccount, err)
	}
	minted := &rest.Config{Host: config.Host, Proxy: config.Proxy, BearerToken: token.Status.Token, TLSClientConfig: rest.TLSClientConfig{
		Insecure: config.Insecure, ServerName: config.ServerName, CAFile: config.CAFile, CAData: config.CAData}}
	// The kubeconfig may be read where the CA's file is not.
	if err := rest.LoadTLSFiles(minted); err != nil {
		return nil, time.Time{}, fmt.Errorf("read the cluster's CA: %w", err)
	}
	minted.CAFile = ""
	kubeconfig, err := kubeconfigBytes(minted)
	return kubeconfig, token.Status.ExpirationTimestamp.Time, err
}
