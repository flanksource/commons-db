package aws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

const iamAPIVersion = "2010-05-08"

// IAM is the Identity and Access Management client (query protocol). It has what
// an installer needs to let an OIDC issuer assume roles.
type IAM struct{ svc *service }

// IAM returns the IAM client. IAM has one endpoint in each partition, which only
// takes requests signed for the partition's own region.
func (s *Session) IAM() *IAM {
	region, host := "us-east-1", "iam.amazonaws.com"
	switch {
	case strings.HasPrefix(s.options.Region, "cn-"):
		region, host = "cn-north-1", "iam.cn-north-1.amazonaws.com.cn"
	case strings.HasPrefix(s.options.Region, "us-gov-"):
		region, host = "us-gov-west-1", "iam.us-gov.amazonaws.com"
	}
	global := *s
	global.options.Region = region
	svc := global.newService(ServiceIAM, "iam", "iam")
	if s.serviceEndpoints[ServiceIAM] == "" {
		svc.baseURL = "https://" + host
	}
	return &IAM{svc: svc}
}

// OIDCProvider is an issuer whose tokens roles can trust. URL has no scheme when
// IAM returns it.
type OIDCProvider struct {
	URL       string   `xml:"Url"`
	ClientIDs []string `xml:"ClientIDList>member"`
}

// GetOIDCProvider reads a provider by ARN.
func (c *IAM) GetOIDCProvider(ctx context.Context, arn string) (*OIDCProvider, error) {
	var out struct {
		Result OIDCProvider `xml:"GetOpenIDConnectProviderResult"`
	}
	if err := c.query(ctx, "GetOpenIDConnectProvider", url.Values{"OpenIDConnectProviderArn": {arn}}, &out); err != nil {
		return nil, err
	}
	return &out.Result, nil
}

// CreateOIDCProvider trusts an https issuer for the audiences in ClientIDs, and
// returns the provider's ARN. IAM reads the issuer's certificate itself.
func (c *IAM) CreateOIDCProvider(ctx context.Context, provider OIDCProvider) (string, error) {
	if !strings.HasPrefix(provider.URL, "https://") || len(provider.ClientIDs) == 0 {
		return "", fmt.Errorf("aws iam CreateOpenIDConnectProvider: want an https issuer and at least one audience, got %+v", provider)
	}
	params := url.Values{"Url": {provider.URL}}
	for i, id := range provider.ClientIDs {
		params.Set(fmt.Sprintf("ClientIDList.member.%d", i+1), id)
	}
	var out struct {
		ARN string `xml:"CreateOpenIDConnectProviderResult>OpenIDConnectProviderArn"`
	}
	err := c.query(ctx, "CreateOpenIDConnectProvider", params, &out)
	return out.ARN, err
}

// AddOIDCProviderClientID adds an audience to a provider. Adding one that is
// there already succeeds.
func (c *IAM) AddOIDCProviderClientID(ctx context.Context, arn, clientID string) error {
	return c.query(ctx, "AddClientIDToOpenIDConnectProvider", url.Values{"OpenIDConnectProviderArn": {arn}, "ClientID": {clientID}}, nil)
}

// DeleteOIDCProvider deletes a provider. Roles that trust it stay, and can no
// longer be assumed through it.
func (c *IAM) DeleteOIDCProvider(ctx context.Context, arn string) error {
	return c.query(ctx, "DeleteOpenIDConnectProvider", url.Values{"OpenIDConnectProviderArn": {arn}}, nil)
}

// Role is an IAM role.
type Role struct {
	Name string
	// ARN is set by IAM.
	ARN         string
	Description string
	// Trust says who can assume the role.
	Trust PolicyDocument
	// MaxSessionSeconds is 3600 when it is zero.
	MaxSessionSeconds int
}

type roleXML struct {
	Name              string `xml:"RoleName"`
	ARN               string `xml:"Arn"`
	Description       string `xml:"Description"`
	Trust             string `xml:"AssumeRolePolicyDocument"`
	MaxSessionSeconds int    `xml:"MaxSessionDuration"`
}

// GetRole reads a role by name.
func (c *IAM) GetRole(ctx context.Context, name string) (*Role, error) {
	var out struct {
		Role roleXML `xml:"GetRoleResult>Role"`
	}
	if err := c.query(ctx, "GetRole", url.Values{"RoleName": {name}}, &out); err != nil {
		return nil, err
	}
	role := &Role{Name: out.Role.Name, ARN: out.Role.ARN, Description: out.Role.Description, MaxSessionSeconds: out.Role.MaxSessionSeconds}
	// IAM returns policy documents percent-encoded (RFC 3986).
	trust, err := url.PathUnescape(out.Role.Trust)
	if err != nil {
		return nil, fmt.Errorf("aws iam GetRole: decoding the trust policy of %s: %w", name, err)
	}
	if err := json.Unmarshal([]byte(trust), &role.Trust); err != nil {
		return nil, fmt.Errorf("aws iam GetRole: decoding the trust policy of %s: %w", name, err)
	}
	return role, nil
}

// CreateRole creates a role and returns its ARN.
func (c *IAM) CreateRole(ctx context.Context, role Role) (string, error) {
	trust, err := json.Marshal(role.Trust)
	if err != nil {
		return "", fmt.Errorf("aws iam CreateRole: %w", err)
	}
	params := url.Values{"RoleName": {role.Name}, "AssumeRolePolicyDocument": {string(trust)}}
	if role.Description != "" {
		params.Set("Description", role.Description)
	}
	if role.MaxSessionSeconds != 0 {
		params.Set("MaxSessionDuration", fmt.Sprint(role.MaxSessionSeconds))
	}
	var out struct {
		ARN string `xml:"CreateRoleResult>Role>Arn"`
	}
	err = c.query(ctx, "CreateRole", params, &out)
	return out.ARN, err
}

// SetRoleTrust replaces who can assume a role.
func (c *IAM) SetRoleTrust(ctx context.Context, name string, trust PolicyDocument) error {
	document, err := json.Marshal(trust)
	if err != nil {
		return fmt.Errorf("aws iam UpdateAssumeRolePolicy: %w", err)
	}
	return c.query(ctx, "UpdateAssumeRolePolicy", url.Values{"RoleName": {name}, "PolicyDocument": {string(document)}}, nil)
}

// PutRolePolicy creates or replaces one of a role's inline policies.
func (c *IAM) PutRolePolicy(ctx context.Context, role, policy string, permissions PolicyDocument) error {
	document, err := json.Marshal(permissions)
	if err != nil {
		return fmt.Errorf("aws iam PutRolePolicy: %w", err)
	}
	return c.query(ctx, "PutRolePolicy", url.Values{"RoleName": {role}, "PolicyName": {policy}, "PolicyDocument": {string(document)}}, nil)
}

// AttachRolePolicy attaches a managed policy to a role. Attaching it again
// succeeds.
func (c *IAM) AttachRolePolicy(ctx context.Context, role, policyARN string) error {
	return c.query(ctx, "AttachRolePolicy", url.Values{"RoleName": {role}, "PolicyArn": {policyARN}}, nil)
}

// DeleteRolePolicy deletes one of a role's inline policies.
func (c *IAM) DeleteRolePolicy(ctx context.Context, role, policy string) error {
	return c.query(ctx, "DeleteRolePolicy", url.Values{"RoleName": {role}, "PolicyName": {policy}}, nil)
}

// DetachRolePolicy detaches a managed policy from a role.
func (c *IAM) DetachRolePolicy(ctx context.Context, role, policyARN string) error {
	return c.query(ctx, "DetachRolePolicy", url.Values{"RoleName": {role}, "PolicyArn": {policyARN}}, nil)
}

// DeleteRole deletes a role, which must have no policies left.
func (c *IAM) DeleteRole(ctx context.Context, name string) error {
	return c.query(ctx, "DeleteRole", url.Values{"RoleName": {name}}, nil)
}

// OutboundIssuer is the issuer of the tokens that AWS signs for this account's roles
// (sts:GetWebIdentityToken). It is empty while the account has that turned off.
func (c *IAM) OutboundIssuer(ctx context.Context) (string, error) {
	var out struct {
		Result struct {
			Issuer  string `xml:"IssuerIdentifier"`
			Enabled bool   `xml:"JwtVendingEnabled"`
		} `xml:"GetOutboundWebIdentityFederationInfoResult"`
	}
	err := c.query(ctx, "GetOutboundWebIdentityFederationInfo", nil, &out)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code == "FeatureDisabled" || err == nil && !out.Result.Enabled {
		return "", nil
	}
	return out.Result.Issuer, err
}

// EnableOutboundIssuer lets every role of the account that has permission get tokens
// that others can verify, and returns their issuer. It succeeds when that is on.
func (c *IAM) EnableOutboundIssuer(ctx context.Context) (string, error) {
	var out struct {
		Issuer string `xml:"EnableOutboundWebIdentityFederationResult>IssuerIdentifier"`
	}
	err := c.query(ctx, "EnableOutboundWebIdentityFederation", nil, &out)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code == "FeatureEnabled" {
		return c.OutboundIssuer(ctx)
	}
	return out.Issuer, err
}

func (c *IAM) query(ctx context.Context, operation string, params url.Values, out any) error {
	return c.svc.queryCall(ctx, iamAPIVersion, operation, params, out)
}
