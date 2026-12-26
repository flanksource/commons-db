package gcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
)

const (
	iamDefaultRoot = "https://iam.googleapis.com"
	iamAPIPath     = "/v1"

	// policyVersion is the one that has conditions. Reading or writing another
	// loses them.
	policyVersion = 3
)

// IAMClient talks to the IAM REST API: service accounts and workload identity
// federation.
type IAMClient struct{ *api }

// NewIAMClient builds an IAM client.
func NewIAMClient(opts Options) (*IAMClient, error) {
	client, err := newInstallAPI(opts, iamDefaultRoot, iamAPIPath)
	if err != nil {
		return nil, err
	}
	return &IAMClient{api: client}, nil
}

// Policy is who has which role on a resource. Etag must be the one that was read.
type Policy struct {
	Version      int       `json:"version,omitempty"`
	Etag         string    `json:"etag,omitempty"`
	Bindings     []Binding `json:"bindings,omitempty"`
	AuditConfigs []any     `json:"auditConfigs,omitempty"`
}

// Binding gives members a role, while Condition holds if there is one.
type Binding struct {
	Role      string     `json:"role"`
	Members   []string   `json:"members"`
	Condition *Condition `json:"condition,omitempty"`
}

// Condition is a CEL condition of a Binding.
type Condition struct {
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Expression  string `json:"expression"`
}

// Grant gives a member a role without a condition, and reports whether that
// changed the policy.
func (p *Policy) Grant(role, member string) bool {
	for i, binding := range p.Bindings {
		if binding.Role != role || binding.Condition != nil {
			continue
		}
		if slices.Contains(binding.Members, member) {
			return false
		}
		p.Bindings[i].Members = append(slices.Clone(binding.Members), member)
		return true
	}
	p.Bindings = append(p.Bindings, Binding{Role: role, Members: []string{member}})
	return true
}

type policyRequest struct {
	Policy Policy `json:"policy"`
}

// ServiceAccount is a service account of a project.
type ServiceAccount struct {
	// Name is projects/<project>/serviceAccounts/<email>.
	Name        string `json:"name,omitempty"`
	Email       string `json:"email,omitempty"`
	UniqueID    string `json:"uniqueId,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	Description string `json:"description,omitempty"`
	Disabled    bool   `json:"disabled,omitempty"`
}

var (
	accountName  = regexp.MustCompile(`^projects/(?:-|[a-z0-9][a-z0-9.:-]*)/serviceAccounts/[A-Za-z0-9][A-Za-z0-9@._-]*$`)
	poolName     = regexp.MustCompile(`^projects/(?:-|[a-z0-9][a-z0-9.:-]*)/locations/global/workloadIdentityPools/[a-z0-9-]{4,32}$`)
	providerName = regexp.MustCompile(`^(projects/(?:-|[a-z0-9][a-z0-9.:-]*)/locations/global/workloadIdentityPools/[a-z0-9-]{4,32})/providers/([a-z0-9-]{4,32})$`)
)

// GetServiceAccount reads a service account by its resource name.
func (c *IAMClient) GetServiceAccount(ctx context.Context, name string) (*ServiceAccount, error) {
	if !accountName.MatchString(name) {
		return nil, fmt.Errorf("gcp: invalid service account name %q", name)
	}
	var out ServiceAccount
	if err := c.do(ctx, call{Method: http.MethodGet, URL: c.base + "/" + name, Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateServiceAccount creates <id>@<project>.iam.gserviceaccount.com, without a
// key. Only DisplayName and Description of account count.
func (c *IAMClient) CreateServiceAccount(ctx context.Context, project, id string, account ServiceAccount) (*ServiceAccount, error) {
	body := struct {
		AccountID      string         `json:"accountId"`
		ServiceAccount ServiceAccount `json:"serviceAccount"`
	}{id, ServiceAccount{DisplayName: account.DisplayName, Description: account.Description}}
	var out ServiceAccount
	if err := c.do(ctx, call{Method: http.MethodPost, URL: c.base + "/projects/" + url.PathEscape(project) + "/serviceAccounts", Body: body, Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetServiceAccountPolicy reads who can act as a service account.
func (c *IAMClient) GetServiceAccountPolicy(ctx context.Context, name string) (*Policy, error) {
	if !accountName.MatchString(name) {
		return nil, fmt.Errorf("gcp: invalid service account name %q", name)
	}
	var out Policy
	query := url.Values{"options.requestedPolicyVersion": {fmt.Sprint(policyVersion)}}
	if err := c.do(ctx, call{Method: http.MethodPost, URL: withQuery(c.base+"/"+name+":getIamPolicy", query), Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetServiceAccountPolicy replaces who can act as a service account. It fails
// with a conflict when somebody changed the policy since it was read.
func (c *IAMClient) SetServiceAccountPolicy(ctx context.Context, name string, policy Policy) error {
	if !accountName.MatchString(name) {
		return fmt.Errorf("gcp: invalid service account name %q", name)
	}
	return c.setPolicy(ctx, c.base+"/"+name, policy)
}

// setPolicy requires the etag: without one, Google overwrites whatever is there.
func (a *api) setPolicy(ctx context.Context, resource string, policy Policy) error {
	if policy.Etag == "" {
		return errors.New("gcp: an IAM policy can only be set with the etag it was read with")
	}
	policy.Version = policyVersion
	return a.do(ctx, call{Method: http.MethodPost, URL: resource + ":setIamPolicy", Body: policyRequest{policy}})
}

// StateDeleted is the State of a pool or provider for 30 days after it was
// deleted. Its name cannot be used until then.
const StateDeleted = "DELETED"

// WorkloadIdentityPool holds the identities of an outside issuer.
type WorkloadIdentityPool struct {
	// Name is projects/<number>/locations/global/workloadIdentityPools/<id>.
	Name        string `json:"name,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	Description string `json:"description,omitempty"`
	State       string `json:"state,omitempty"`
	Disabled    bool   `json:"disabled,omitempty"`
}

// GetWorkloadIdentityPool reads a pool by its resource name.
func (c *IAMClient) GetWorkloadIdentityPool(ctx context.Context, name string) (*WorkloadIdentityPool, error) {
	if !poolName.MatchString(name) {
		return nil, fmt.Errorf("gcp: invalid workload identity pool name %q", name)
	}
	var out WorkloadIdentityPool
	if err := c.do(ctx, call{Method: http.MethodGet, URL: c.base + "/" + name, Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateWorkloadIdentityPool creates the pool that pool.Name names. Wait for the
// operation before using it.
func (c *IAMClient) CreateWorkloadIdentityPool(ctx context.Context, pool WorkloadIdentityPool) (*Operation, error) {
	if !poolName.MatchString(pool.Name) {
		return nil, fmt.Errorf("gcp: invalid workload identity pool name %q", pool.Name)
	}
	parent, id := cutLast(pool.Name)
	pool.Name, pool.State = "", ""
	return c.start(ctx, call{Method: http.MethodPost, URL: withQuery(c.base+"/"+parent, url.Values{"workloadIdentityPoolId": {id}}), Body: pool})
}

// WorkloadIdentityProvider is an OIDC issuer that a pool trusts.
type WorkloadIdentityProvider struct {
	// Name is <pool>/providers/<id>.
	Name        string `json:"name,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	Description string `json:"description,omitempty"`
	State       string `json:"state,omitempty"`
	Disabled    bool   `json:"disabled"`
	// AttributeMapping must have google.subject.
	AttributeMapping map[string]string `json:"attributeMapping"`
	// AttributeCondition is CEL that a token has to meet.
	AttributeCondition string       `json:"attributeCondition"`
	OIDC               OIDCSettings `json:"oidc"`
}

// OIDCSettings are how a provider checks tokens.
type OIDCSettings struct {
	IssuerURI string `json:"issuerUri"`
	// AllowedAudiences is the provider's own resource name when it is empty.
	AllowedAudiences []string `json:"allowedAudiences"`
	// JWKSJSON has the issuer's keys. Without it, Google reads them from the issuer.
	JWKSJSON string `json:"jwksJson,omitempty"`
	// DiscoveryURI is where the issuer says where its keys are, when that is not at
	// the usual path.
	DiscoveryURI string `json:"discoveryUri,omitempty"`
}

func (p WorkloadIdentityProvider) validate() error {
	if !providerName.MatchString(p.Name) {
		return fmt.Errorf("gcp: invalid workload identity provider name %q", p.Name)
	}
	if p.OIDC.IssuerURI == "" || p.AttributeMapping["google.subject"] == "" {
		return fmt.Errorf("gcp: workload identity provider %s needs an issuer and a mapping for google.subject", p.Name)
	}
	return nil
}

// GetWorkloadIdentityProvider reads a provider by its resource name.
func (c *IAMClient) GetWorkloadIdentityProvider(ctx context.Context, name string) (*WorkloadIdentityProvider, error) {
	if !providerName.MatchString(name) {
		return nil, fmt.Errorf("gcp: invalid workload identity provider name %q", name)
	}
	var out WorkloadIdentityProvider
	if err := c.do(ctx, call{Method: http.MethodGet, URL: c.base + "/" + name, Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateWorkloadIdentityProvider creates the provider that provider.Name names.
func (c *IAMClient) CreateWorkloadIdentityProvider(ctx context.Context, provider WorkloadIdentityProvider) (*Operation, error) {
	if err := provider.validate(); err != nil {
		return nil, err
	}
	parent, id := cutLast(provider.Name)
	provider.Name, provider.State = "", ""
	return c.start(ctx, call{Method: http.MethodPost, URL: withQuery(c.base+"/"+parent, url.Values{"workloadIdentityPoolProviderId": {id}}), Body: provider})
}

// UpdateWorkloadIdentityProvider replaces every setting of a provider.
func (c *IAMClient) UpdateWorkloadIdentityProvider(ctx context.Context, provider WorkloadIdentityProvider) (*Operation, error) {
	if err := provider.validate(); err != nil {
		return nil, err
	}
	name := provider.Name
	provider.Name, provider.State = "", ""
	mask := url.Values{"updateMask": {"displayName,description,disabled,attributeMapping,attributeCondition,oidc"}}
	return c.start(ctx, call{Method: http.MethodPatch, URL: withQuery(c.base+"/"+name, mask), Body: provider})
}

func cutLast(name string) (parent, id string) {
	for i := len(name) - 1; i >= 0; i-- {
		if name[i] == '/' {
			return name[:i], name[i+1:]
		}
	}
	return "", name
}
