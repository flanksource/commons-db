//go:build !wasm

package connection

import (
	"fmt"
	"net/http"

	"github.com/flanksource/commons-db/context"
	dutyKubernetes "github.com/flanksource/commons-db/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	api "k8s.io/client-go/tools/clientcmd/api"
)

// No connection and no kubeconfig means "use the ambient cluster" —
// $KUBECONFIG, ~/.kube/config, or the in-cluster service account.
func ambientCluster(ctx context.Context) (*rest.Config, error) {
	return dutyKubernetes.AmbientConfig(ctx.Logger)
}

// proxyURL is the proxy config reaches its server through, "" for none of its own.
func proxyURL(config *rest.Config) (string, error) {
	if config.Proxy == nil {
		return "", nil
	}
	server, _, err := rest.DefaultServerUrlFor(config)
	if err != nil {
		return "", err
	}
	proxy, err := config.Proxy(&http.Request{URL: server})
	if err != nil || proxy == nil {
		return "", err
	}
	return proxy.String(), nil
}

func kubeconfigBytes(config *rest.Config) ([]byte, error) {
	proxy, err := proxyURL(config)
	if err != nil {
		return nil, fmt.Errorf("the proxy of %s: %w", config.Host, err)
	}
	return clientcmd.Write(api.Config{
		CurrentContext: "connection",
		Contexts:       map[string]*api.Context{"connection": {Cluster: "connection", AuthInfo: "connection"}},
		Clusters:       map[string]*api.Cluster{"connection": {Server: config.Host, ProxyURL: proxy, CertificateAuthority: config.CAFile, CertificateAuthorityData: config.CAData, InsecureSkipTLSVerify: config.Insecure, TLSServerName: config.ServerName}},
		AuthInfos:      map[string]*api.AuthInfo{"connection": {Token: config.BearerToken, TokenFile: config.BearerTokenFile, Username: config.Username, Password: config.Password, ClientCertificate: config.CertFile, ClientCertificateData: config.CertData, ClientKey: config.KeyFile, ClientKeyData: config.KeyData, Exec: config.ExecProvider, AuthProvider: config.AuthProvider, Impersonate: config.Impersonate.UserName, ImpersonateUID: config.Impersonate.UID, ImpersonateGroups: config.Impersonate.Groups, ImpersonateUserExtra: config.Impersonate.Extra}},
	})
}
