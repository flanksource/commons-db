package light

import (
	"context"
	"errors"
	"strings"
	"time"

	auth "k8s.io/api/authentication/v1"
	core "k8s.io/api/core/v1"
	networking "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/conversion/queryparams"
)

type Core struct{ client *Client }
type Networking struct{ client *Client }

func (c *Client) CoreV1() Core { return Core{c} }

func (c *Client) NetworkingV1() Networking { return Networking{c} }

type Resource[T any] struct {
	client *Client
	path   []string
}

func corePath(ns, kind string) []string {
	return []string{"api", "v1", "namespaces", ns, kind}
}

func (c Core) ConfigMaps(ns string) Resource[core.ConfigMap] {
	return Resource[core.ConfigMap]{c.client, corePath(ns, "configmaps")}
}

func (c Core) Services(ns string) Resource[core.Service] {
	return Resource[core.Service]{c.client, corePath(ns, "services")}
}

func (c Networking) Ingresses(ns string) Resource[networking.Ingress] {
	return Resource[networking.Ingress]{c.client, []string{"apis", "networking.k8s.io", "v1", "namespaces", ns, "ingresses"}}
}

func (r Resource[T]) Get(ctx context.Context, name string, opts metav1.GetOptions) (*T, error) {
	query, err := queryparams.Convert(&opts)
	if err != nil {
		return nil, err
	}
	out := new(T)
	if err := r.client.do(ctx, readResource, nil, out, append(r.path, name), query); err != nil {
		return nil, err
	}
	return out, nil
}

type Secrets struct{ Resource[core.Secret] }

func (c Core) Secrets(ns string) Secrets {
	return Secrets{Resource[core.Secret]{c.client, corePath(ns, "secrets")}}
}

func (s Secrets) List(ctx context.Context, opts metav1.ListOptions) (*core.SecretList, error) {
	if opts.Watch {
		return nil, errors.New("watching secrets is unsupported")
	}
	query, err := queryparams.Convert(&opts)
	if err != nil {
		return nil, err
	}
	out := new(core.SecretList)
	if err := s.client.do(ctx, readResource, nil, out, s.path, query); err != nil {
		return nil, err
	}
	return out, nil
}

type ServiceAccounts struct {
	client *Client
	path   []string
}

func (c Core) ServiceAccounts(ns string) ServiceAccounts {
	return ServiceAccounts{c.client, corePath(ns, "serviceaccounts")}
}

func (s ServiceAccounts) CreateToken(ctx context.Context, name string, token *auth.TokenRequest, opts metav1.CreateOptions) (*auth.TokenRequest, error) {
	if token == nil {
		return nil, errors.New("token request required")
	}
	query, err := queryparams.Convert(&opts)
	if err != nil {
		return nil, err
	}
	body := *token
	body.TypeMeta = metav1.TypeMeta{Kind: "TokenRequest", APIVersion: "authentication.k8s.io/v1"}
	out := new(auth.TokenRequest)
	if err := s.client.do(ctx, createToken, &body, out, append(s.path, name, "token"), query); err != nil {
		return nil, err
	}
	if strings.TrimSpace(out.Status.Token) == "" {
		return nil, errors.New("empty service account token")
	}
	if !out.Status.ExpirationTimestamp.Time.After(time.Now()) {
		return nil, errors.New("service account token has missing or expired expirationTimestamp")
	}
	return out, nil
}
