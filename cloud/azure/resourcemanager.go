package azure

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	commonshttp "github.com/flanksource/commons/http"
	"github.com/flanksource/commons/http/middlewares/azuread"

	"github.com/flanksource/commons-db/cloud/internal/endpoint"
)

const (
	resourceManagerRoot = "https://management.azure.com"

	resourcesAPIVersion       = "2021-04-01"
	managedIdentityAPIVersion = "2024-11-30"
	authorizationAPIVersion   = "2022-04-01"
)

// ResourceManagerOptions configures a ResourceManagerClient.
type ResourceManagerOptions struct {
	SubscriptionID string
	Credential     azuread.Credential
	// Endpoint is that of a sovereign cloud, and also its token audience. It is
	// https://management.azure.com when empty.
	Endpoint string
	// Scope overrides the token scope, which is otherwise Endpoint's.
	Scope string
	// SkipTLSVerify disables server certificate verification.
	SkipTLSVerify bool
}

// ResourceManagerClient sets up what an installer needs in one subscription:
// resource groups, managed identities that trust an OIDC issuer, their roles, and
// whatever a template says.
// Its Put methods create or update, so that they can be repeated.
type ResourceManagerClient struct {
	client       *commonshttp.Client
	root         string
	subscription string
}

// NewResourceManagerClient builds a client for one subscription.
func NewResourceManagerClient(opts ResourceManagerOptions) (*ResourceManagerClient, error) {
	if opts.SubscriptionID == "" {
		return nil, errors.New("azure: subscription ID is required")
	}
	root := strings.TrimRight(opts.Endpoint, "/")
	if root == "" {
		root = resourceManagerRoot
	}
	if !endpoint.SecureRoot(root) {
		return nil, fmt.Errorf("azure: invalid endpoint %q: want an https URL", endpoint.Redact(root))
	}
	scope := opts.Scope
	if scope == "" {
		scope = root + "/.default"
	}
	client, err := newClient(opts.Credential, scope, opts.SkipTLSVerify)
	if err != nil {
		return nil, err
	}
	return &ResourceManagerClient{client: client, root: root, subscription: "/subscriptions/" + url.PathEscape(opts.SubscriptionID)}, nil
}

// resource is one request to Azure Resource Manager.
type resource struct {
	method, id, version string
	in, out             any
}

func (c *ResourceManagerClient) do(ctx context.Context, r resource) error {
	req := c.client.R(ctx).Header("Accept", "application/json").QueryParam("api-version", r.version)
	if r.in != nil {
		req = req.Header("Content-Type", "application/json")
		if err := req.Body(r.in); err != nil {
			return fmt.Errorf("azure: %s %s: %w", r.method, r.id, err)
		}
	}
	resp, err := req.Do(r.method, c.root+r.id)
	if err != nil {
		return fmt.Errorf("azure: %s %s: %w", r.method, r.id, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if !resp.IsOK() {
		return newAPIError(resp)
	}
	if r.out == nil {
		return nil
	}
	if err := resp.Into(r.out); err != nil {
		return fmt.Errorf("azure: %s %s: decoding response: %w", r.method, r.id, err)
	}
	return nil
}

// RegisterProvider turns on a resource provider such as
// Microsoft.ManagedIdentity, and returns its registration state. It is ready when
// ProviderState says Registered.
func (c *ResourceManagerClient) RegisterProvider(ctx context.Context, namespace string) (string, error) {
	return c.provider(ctx, http.MethodPost, namespace, "/register")
}

// ProviderState is the registration state of a resource provider.
func (c *ResourceManagerClient) ProviderState(ctx context.Context, namespace string) (string, error) {
	return c.provider(ctx, http.MethodGet, namespace, "")
}

func (c *ResourceManagerClient) provider(ctx context.Context, method, namespace, action string) (string, error) {
	var out struct {
		RegistrationState string `json:"registrationState"`
	}
	err := c.do(ctx, resource{method: method, id: c.subscription + "/providers/" + url.PathEscape(namespace) + action, version: resourcesAPIVersion, out: &out})
	return out.RegistrationState, err
}

// ResourceGroup holds resources of one subscription.
type ResourceGroup struct {
	ID       string            `json:"id,omitempty"`
	Name     string            `json:"name,omitempty"`
	Location string            `json:"location"`
	Tags     map[string]string `json:"tags,omitempty"`
}

// GetResourceGroup reads a resource group by name.
func (c *ResourceManagerClient) GetResourceGroup(ctx context.Context, name string) (*ResourceGroup, error) {
	var out ResourceGroup
	if err := c.do(ctx, resource{method: http.MethodGet, id: c.group(name), version: resourcesAPIVersion, out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// PutResourceGroup creates or updates a resource group. Its tags replace those
// that are there.
func (c *ResourceManagerClient) PutResourceGroup(ctx context.Context, group ResourceGroup) (*ResourceGroup, error) {
	if group.Name == "" || group.Location == "" {
		return nil, fmt.Errorf("azure: a resource group needs a name and a location, got %+v", group)
	}
	var out ResourceGroup
	in := ResourceGroup{Location: group.Location, Tags: group.Tags}
	if err := c.do(ctx, resource{method: http.MethodPut, id: c.group(group.Name), version: resourcesAPIVersion, in: in, out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *ResourceManagerClient) group(name string) string {
	return c.subscription + "/resourceGroups/" + url.PathEscape(name)
}

// IdentityRef names a user-assigned managed identity.
type IdentityRef struct{ ResourceGroup, Name string }

func (c *ResourceManagerClient) identity(ref IdentityRef) (string, error) {
	if ref.ResourceGroup == "" || ref.Name == "" {
		return "", fmt.Errorf("azure: a managed identity needs a resource group and a name, got %+v", ref)
	}
	return c.group(ref.ResourceGroup) + "/providers/Microsoft.ManagedIdentity/userAssignedIdentities/" + url.PathEscape(ref.Name), nil
}

// ManagedIdentity is a user-assigned managed identity.
type ManagedIdentity struct {
	ID       string `json:"id"`
	Location string `json:"location"`
	// Properties are set by Azure: PrincipalID is for role assignments, and
	// ClientID and TenantID for signing in.
	Properties struct {
		PrincipalID string `json:"principalId"`
		ClientID    string `json:"clientId"`
		TenantID    string `json:"tenantId"`
	} `json:"properties"`
}

// PutManagedIdentity creates a managed identity, or returns the one that is there.
func (c *ResourceManagerClient) PutManagedIdentity(ctx context.Context, ref IdentityRef, location string) (*ManagedIdentity, error) {
	id, err := c.identity(ref)
	if err != nil {
		return nil, err
	}
	var out ManagedIdentity
	if err := c.do(ctx, resource{method: http.MethodPut, id: id, version: managedIdentityAPIVersion, in: map[string]string{"location": location}, out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// FederatedCredential lets tokens of an OIDC issuer sign in as a managed
// identity. Issuer and Subject must match a token's exactly.
type FederatedCredential struct {
	Name      string   `json:"-"`
	Issuer    string   `json:"issuer"`
	Subject   string   `json:"subject"`
	Audiences []string `json:"audiences"`
}

// PutFederatedCredential creates or replaces a credential of a managed identity.
func (c *ResourceManagerClient) PutFederatedCredential(ctx context.Context, ref IdentityRef, credential FederatedCredential) error {
	id, err := c.identity(ref)
	if err != nil {
		return err
	}
	if credential.Name == "" || credential.Issuer == "" || credential.Subject == "" || len(credential.Audiences) == 0 {
		return fmt.Errorf("azure: a federated credential needs a name, an issuer, a subject and audiences, got %+v", credential)
	}
	return c.do(ctx, resource{method: http.MethodPut, id: id + "/federatedIdentityCredentials/" + url.PathEscape(credential.Name),
		version: managedIdentityAPIVersion, in: map[string]any{"properties": credential}})
}

// RoleAssignment gives a service principal, such as a managed identity, a role.
type RoleAssignment struct {
	// Scope is the resource ID that the role is on, such as a ResourceGroup's. It must
	// be the client's subscription or something in it.
	Scope string
	// RoleDefinitionID is the GUID of the role.
	RoleDefinitionID string
	PrincipalID      string
}

var (
	guid = regexp.MustCompile(`^[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}$`)
	// resourceID has no segment of dots alone, and nothing that ends a path. $root is
	// a container that a storage account can have.
	resourceID = regexp.MustCompile(`^(/([.]*[\p{L}\p{N}_()~-][\p{L}\p{N}_.()~-]*|\$root))+$`)
)

// name is the same for the same assignment, so that repeating it changes nothing.
func (a RoleAssignment) name() string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.Join([]string{a.Scope, a.RoleDefinitionID, a.PrincipalID}, "\n"))))
	sum[6], sum[8] = sum[6]&0x0f|0x80, sum[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

// AssignRole gives a role. It succeeds when the principal has it already.
func (c *ResourceManagerClient) AssignRole(ctx context.Context, assignment RoleAssignment) error {
	scope := strings.TrimRight(assignment.Scope, "/")
	if !resourceID.MatchString(scope) || !strings.HasPrefix(strings.ToLower(scope)+"/", strings.ToLower(c.subscription)+"/") {
		return fmt.Errorf("azure: a role assignment needs a scope in %s, got %q", c.subscription, assignment.Scope)
	}
	if !guid.MatchString(assignment.RoleDefinitionID) || assignment.PrincipalID == "" {
		return fmt.Errorf("azure: a role assignment needs the GUID of a role and a principal, got %+v", assignment)
	}
	in := map[string]any{"properties": map[string]string{
		"roleDefinitionId": c.subscription + "/providers/Microsoft.Authorization/roleDefinitions/" + assignment.RoleDefinitionID,
		"principalId":      assignment.PrincipalID,
		// Without the type, Azure looks the principal up, and a new one is often
		// not found yet.
		"principalType": "ServicePrincipal",
	}}
	err := c.do(ctx, resource{method: http.MethodPut, version: authorizationAPIVersion, in: in,
		id: scope + "/providers/Microsoft.Authorization/roleAssignments/" + assignment.name()})
	// Somebody else may have given the role, under another name.
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code == "RoleAssignmentExists" {
		return nil
	}
	return err
}
