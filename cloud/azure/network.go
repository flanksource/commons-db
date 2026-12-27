package azure

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	networkAPIVersion = "2024-05-01"

	provisioningFirstDelay = 500 * time.Millisecond
	provisioningMaxDelay   = 10 * time.Second
)

// ResourceRef names a resource in a resource group.
type ResourceRef struct{ ResourceGroup, Name string }

// networkID is the resource ID of something of Microsoft.Network.
func (c *ResourceManagerClient) networkID(kind string, ref ResourceRef) (string, error) {
	if ref.ResourceGroup == "" || ref.Name == "" {
		return "", fmt.Errorf("azure: %s need a resource group and a name, got %+v", kind, ref)
	}
	return c.group(ref.ResourceGroup) + "/providers/Microsoft.Network/" + kind + "/" + url.PathEscape(ref.Name), nil
}

// provisioned is what every resource says about how far Azure is with it.
type provisioned struct {
	ID         string `json:"id"`
	Properties struct {
		State string `json:"provisioningState"`
	} `json:"properties"`
}

// put makes a resource and waits until Azure is done. It returns its resource ID.
func (c *ResourceManagerClient) put(ctx context.Context, id, version string, in any) (string, error) {
	var out provisioned
	if err := c.do(ctx, resource{method: http.MethodPut, id: id, version: version, in: in, out: &out}); err != nil {
		return "", err
	}
	return c.await(ctx, id, version, out)
}

// await returns the ID of a resource once Azure is done with it.
func (c *ResourceManagerClient) await(ctx context.Context, id, version string, out provisioned) (string, error) {
	for delay := provisioningFirstDelay; ; delay = min(delay*2, provisioningMaxDelay) {
		switch out.Properties.State {
		// A resource that says nothing was there at once.
		case "Succeeded", "":
			if out.ID != "" {
				return out.ID, nil
			}
			return url.PathUnescape(id)
		case "Failed", "Canceled":
			return "", fmt.Errorf("azure: %s: provisioning ended as %s", id, out.Properties.State)
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("azure: waiting for %s, which is %s: %w", id, out.Properties.State, ctx.Err())
		case <-time.After(delay):
		}
		out = provisioned{}
		if err := c.do(ctx, resource{method: http.MethodGet, id: id, version: version, out: &out}); err != nil {
			return "", err
		}
	}
}

// VirtualNetwork is a private network.
type VirtualNetwork struct {
	ResourceRef
	Location string
	// CIDRs are its address space.
	CIDRs []string
}

// CreateVirtualNetwork creates a virtual network without subnets, and returns its
// resource ID. One that is there stays as it is, whatever its CIDRs. Only one
// installer may do this at a time: Azure has no way to create but not replace, so
// two at once can end with the CIDRs of either.
func (c *ResourceManagerClient) CreateVirtualNetwork(ctx context.Context, network VirtualNetwork) (string, error) {
	id, err := c.networkID("virtualNetworks", network.ResourceRef)
	if err != nil {
		return "", err
	}
	if network.Location == "" || len(network.CIDRs) == 0 {
		return "", fmt.Errorf("azure: a virtual network needs a location and CIDRs, got %+v", network)
	}
	var found provisioned
	if err := c.do(ctx, resource{method: http.MethodGet, id: id, version: networkAPIVersion, out: &found}); err == nil {
		return c.await(ctx, id, networkAPIVersion, found)
	} else if !IsNotFound(err) {
		return "", err
	}
	return c.put(ctx, id, networkAPIVersion, map[string]any{"location": network.Location,
		"properties": map[string]any{"addressSpace": map[string]any{"addressPrefixes": network.CIDRs}}})
}

// SecurityRule lets traffic through a security group, or stops it.
type SecurityRule struct {
	Name string
	// Priority is 100 to 4096, and the lowest decides.
	Priority int
	// Outbound is for traffic that leaves.
	Outbound bool
	// Deny stops the traffic.
	Deny bool
	// Protocol is Tcp, Udp, Icmp or *.
	Protocol string
	// Source and Destination are a CIDR, a service tag such as AzureCloud, or *.
	Source, Destination string
	// Ports are those of the destination, such as 443 or 8000-9000, or *.
	Ports []string
}

func (r SecurityRule) wire() map[string]any {
	direction, access := "Inbound", "Allow"
	if r.Outbound {
		direction = "Outbound"
	}
	if r.Deny {
		access = "Deny"
	}
	return map[string]any{"name": r.Name, "properties": map[string]any{"priority": r.Priority, "direction": direction, "access": access, "protocol": r.Protocol,
		"sourceAddressPrefix": r.Source, "sourcePortRange": "*", "destinationAddressPrefix": r.Destination, "destinationPortRanges": r.Ports}}
}

// SecurityGroup is a firewall around subnets.
type SecurityGroup struct {
	ResourceRef
	Location string
	Rules    []SecurityRule
}

// PutSecurityGroup creates a security group, or replaces all of its rules, and
// returns its resource ID.
func (c *ResourceManagerClient) PutSecurityGroup(ctx context.Context, group SecurityGroup) (string, error) {
	id, err := c.networkID("networkSecurityGroups", group.ResourceRef)
	if err != nil {
		return "", err
	}
	rules := make([]map[string]any, len(group.Rules))
	for i, rule := range group.Rules {
		if rule.Name == "" || rule.Protocol == "" || rule.Source == "" || rule.Destination == "" || len(rule.Ports) == 0 {
			return "", fmt.Errorf("azure: a security rule needs a name, a protocol, a source, a destination and ports, got %+v", rule)
		}
		rules[i] = rule.wire()
	}
	return c.put(ctx, id, networkAPIVersion, map[string]any{"location": group.Location, "properties": map[string]any{"securityRules": rules}})
}

// Subnet is a range of a virtual network.
type Subnet struct {
	Network ResourceRef
	Name    string
	CIDR    string
	// SecurityGroupID is the resource ID of its SecurityGroup, if it has one.
	SecurityGroupID string
	// Delegation hands the subnet to a service such as Microsoft.App/environments.
	Delegation string
	// OutboundAccess lets machines without a public address reach the internet.
	OutboundAccess bool
}

// PutSubnet creates a subnet, or replaces all of its settings, those that Subnet
// does not have included, and returns its resource ID.
func (c *ResourceManagerClient) PutSubnet(ctx context.Context, subnet Subnet) (string, error) {
	network, err := c.networkID("virtualNetworks", subnet.Network)
	if err != nil {
		return "", err
	}
	if subnet.Name == "" || subnet.CIDR == "" {
		return "", fmt.Errorf("azure: a subnet needs a name and a CIDR, got %+v", subnet)
	}
	properties := map[string]any{"addressPrefix": subnet.CIDR, "defaultOutboundAccess": subnet.OutboundAccess}
	if subnet.SecurityGroupID != "" {
		properties["networkSecurityGroup"] = map[string]string{"id": subnet.SecurityGroupID}
	}
	if subnet.Delegation != "" {
		properties["delegations"] = []any{map[string]any{"name": strings.ReplaceAll(subnet.Delegation, "/", "."), "properties": map[string]string{"serviceName": subnet.Delegation}}}
	}
	return c.put(ctx, network+"/subnets/"+url.PathEscape(subnet.Name), networkAPIVersion, map[string]any{"properties": properties})
}

// PrivateEndpoint reaches one Azure resource from a subnet without the internet.
type PrivateEndpoint struct {
	ResourceRef
	Location string
	SubnetID string
	// TargetID is the resource ID of what it reaches, and Group the part of it, such
	// as vault for a key vault.
	TargetID, Group string
}

// PutPrivateEndpoint creates a private endpoint and returns its resource ID. Names
// still resolve to the public address, until a private DNS zone says otherwise.
func (c *ResourceManagerClient) PutPrivateEndpoint(ctx context.Context, endpoint PrivateEndpoint) (string, error) {
	id, err := c.networkID("privateEndpoints", endpoint.ResourceRef)
	if err != nil {
		return "", err
	}
	if endpoint.SubnetID == "" || endpoint.TargetID == "" || endpoint.Group == "" {
		return "", fmt.Errorf("azure: a private endpoint needs a subnet, a target and its group, got %+v", endpoint)
	}
	return c.put(ctx, id, networkAPIVersion, map[string]any{"location": endpoint.Location, "properties": map[string]any{
		"subnet": map[string]string{"id": endpoint.SubnetID},
		"privateLinkServiceConnections": []any{map[string]any{"name": endpoint.Name, "properties": map[string]any{
			"privateLinkServiceId": endpoint.TargetID, "groupIds": []string{endpoint.Group}}}},
	}})
}
