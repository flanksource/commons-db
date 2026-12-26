package gcp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	computeDefaultRoot = "https://compute.googleapis.com"
	computeAPIPath     = "/compute/v1"
)

// NetworksClient talks to the Compute Engine REST API about networks in one
// project. Its changes return once they are made.
type NetworksClient struct {
	*api
	project string
}

// NewNetworksClient builds a client for the networks of a project.
func NewNetworksClient(project string, opts Options) (*NetworksClient, error) {
	if project == "" {
		return nil, fmt.Errorf("gcp: a project is required")
	}
	client, err := newInstallAPI(opts, computeDefaultRoot, computeAPIPath)
	if err != nil {
		return nil, err
	}
	// Longer than the two minutes that Google can take to answer a wait.
	client.http.Timeout(3 * time.Minute)
	return &NetworksClient{api: client, project: "/projects/" + url.PathEscape(project)}, nil
}

var resourceName = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`)

// at is the path of a resource in a collection, once its names are valid.
func (c *NetworksClient) at(collection string, names ...string) (string, error) {
	for _, name := range names {
		if !resourceName.MatchString(name) {
			return "", fmt.Errorf("gcp: invalid name %q in %s", name, collection)
		}
	}
	return c.project + "/" + strings.Join(append([]string{collection}, names...), "/"), nil
}

func (c *NetworksClient) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, call{Method: http.MethodGet, URL: c.base + path, Out: out})
}

type computeOperation struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	// Region is the URL of the region that has the operation, or empty.
	Region string `json:"region"`
	Error  struct {
		Errors []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	} `json:"error"`
	HTTPStatus int `json:"httpErrorStatusCode"`
}

// change makes a change and waits for it.
func (c *NetworksClient) change(ctx context.Context, method, path string, body any) error {
	// With the same ID in every try, Google does not make a change twice.
	address := withQuery(c.base+path, url.Values{"requestId": {uuid.NewString()}})
	var operation computeOperation
	if err := c.do(ctx, call{Method: method, URL: address, Body: body, Out: &operation}); err != nil {
		return err
	}
	for delay := operationFirstDelay; operation.Status != "DONE"; delay = min(delay*2, operationMaxDelay) {
		scope := "global"
		if operation.Region != "" {
			_, region := cutLast(operation.Region)
			scope = "regions/" + region
		}
		if !operationName.MatchString(scope + "/operations/" + operation.Name) {
			return fmt.Errorf("gcp: invalid operation name %q", operation.Name)
		}
		// Google answers when it is done, or after two minutes, or sooner when it is busy.
		var next computeOperation
		if err := c.do(ctx, call{Method: http.MethodPost, URL: c.base + c.project + "/" + scope + "/operations/" + operation.Name + "/wait", Out: &next}); err != nil {
			return fmt.Errorf("gcp: waiting for %s: %w", operation.Name, err)
		}
		operation = next
		if operation.Status == "DONE" {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("gcp: waiting for %s: %w", operation.Name, ctx.Err())
		case <-time.After(delay):
		}
	}
	if len(operation.Error.Errors) > 0 {
		failure := operation.Error.Errors[0]
		return &APIError{StatusCode: operation.HTTPStatus, Reason: failure.Code, Message: failure.Message}
	}
	return nil
}

// Network is a VPC network. It has no ranges of its own.
type Network struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// SelfLink is set by Google.
	SelfLink string `json:"selfLink,omitempty"`
	// AutoCreateSubnetworks makes a subnetwork in every region.
	AutoCreateSubnetworks bool `json:"autoCreateSubnetworks"`
}

// GetNetwork reads a network by name.
func (c *NetworksClient) GetNetwork(ctx context.Context, name string) (*Network, error) {
	path, err := c.at("global/networks", name)
	if err != nil {
		return nil, err
	}
	var out Network
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateNetwork creates a network. One that is there is an error satisfying
// IsConflict.
func (c *NetworksClient) CreateNetwork(ctx context.Context, network Network) error {
	if _, err := c.at("global/networks", network.Name); err != nil {
		return err
	}
	network.SelfLink = ""
	return c.change(ctx, http.MethodPost, c.project+"/global/networks", network)
}

// DeleteNetwork deletes a network, which must have nothing left in it.
func (c *NetworksClient) DeleteNetwork(ctx context.Context, name string) error {
	return c.delete(ctx, "global/networks", name)
}

func (c *NetworksClient) delete(ctx context.Context, collection, name string) error {
	path, err := c.at(collection, name)
	if err != nil {
		return err
	}
	return c.change(ctx, http.MethodDelete, path, nil)
}

// networkLink is how the API names a network of the project.
func (c *NetworksClient) networkLink(name string) string {
	return strings.TrimPrefix(c.project, "/") + "/global/networks/" + name
}

// Subnetwork is a range of a Network in one region.
type Subnetwork struct {
	Name   string
	Region string
	// Network is the name of its network.
	Network string
	CIDR    string
	// PrivateGoogleAccess lets machines without a public address reach Google's APIs.
	PrivateGoogleAccess bool
	// FlowLogs records samples of the traffic. They are billed by volume.
	FlowLogs bool
}

type subnetworkWire struct {
	Name                  string `json:"name"`
	Network               string `json:"network"`
	IPCIDRRange           string `json:"ipCidrRange"`
	PrivateIPGoogleAccess bool   `json:"privateIpGoogleAccess"`
	LogConfig             *struct {
		Enable bool `json:"enable"`
	} `json:"logConfig,omitempty"`
}

func subnetworks(region string) string { return "regions/" + region + "/subnetworks" }

// GetSubnetwork reads a subnetwork by region and name.
func (c *NetworksClient) GetSubnetwork(ctx context.Context, region, name string) (*Subnetwork, error) {
	path, err := c.at("regions", region)
	if err != nil {
		return nil, err
	}
	if _, err := c.at(subnetworks(region), name); err != nil {
		return nil, err
	}
	var out subnetworkWire
	if err := c.get(ctx, path+"/subnetworks/"+name, &out); err != nil {
		return nil, err
	}
	_, network := cutLast(out.Network)
	return &Subnetwork{Name: out.Name, Region: region, Network: network, CIDR: out.IPCIDRRange, PrivateGoogleAccess: out.PrivateIPGoogleAccess,
		FlowLogs: out.LogConfig != nil && out.LogConfig.Enable}, nil
}

// CreateSubnetwork creates a subnetwork. One that is there is an error satisfying
// IsConflict.
func (c *NetworksClient) CreateSubnetwork(ctx context.Context, subnetwork Subnetwork) error {
	if _, err := c.at("subnetworks", subnetwork.Region, subnetwork.Name, subnetwork.Network); err != nil {
		return err
	}
	in := subnetworkWire{Name: subnetwork.Name, Network: c.networkLink(subnetwork.Network), IPCIDRRange: subnetwork.CIDR, PrivateIPGoogleAccess: subnetwork.PrivateGoogleAccess}
	if subnetwork.FlowLogs {
		in.LogConfig = &struct {
			Enable bool `json:"enable"`
		}{true}
	}
	return c.change(ctx, http.MethodPost, c.project+"/"+subnetworks(subnetwork.Region), in)
}

// DeleteSubnetwork deletes a subnetwork.
func (c *NetworksClient) DeleteSubnetwork(ctx context.Context, region, name string) error {
	if _, err := c.at("regions", region); err != nil {
		return err
	}
	return c.delete(ctx, subnetworks(region), name)
}

// Directions of a Firewall.
const (
	Ingress = "INGRESS"
	Egress  = "EGRESS"
)

// Firewall lets traffic into or out of the machines of a network.
type Firewall struct {
	Name string
	// Network is the name of its network.
	Network     string
	Description string
	// Direction is Ingress or Egress, and Ranges are the CIDRs of the other side.
	Direction string
	Ranges    []string
	// Allowed is what passes. A Firewall without it denies everything.
	Allowed []Allowed
	// TargetServiceAccounts are the emails of those whose machines it is for. Without
	// them it is for every machine of the network.
	TargetServiceAccounts []string
	// Priority decides between firewalls, the lowest first. It is 1000 when it is zero.
	Priority int
}

// Allowed is a protocol such as tcp, udp, icmp or all, and its ports, such as 443 or
// 8000-9000. Without ports it is all of them.
type Allowed struct {
	Protocol string   `json:"IPProtocol"`
	Ports    []string `json:"ports,omitempty"`
}

type firewallWire struct {
	Name                  string    `json:"name"`
	Network               string    `json:"network"`
	Description           string    `json:"description,omitempty"`
	Direction             string    `json:"direction"`
	SourceRanges          []string  `json:"sourceRanges,omitempty"`
	DestinationRanges     []string  `json:"destinationRanges,omitempty"`
	Allowed               []Allowed `json:"allowed,omitempty"`
	Denied                []Allowed `json:"denied,omitempty"`
	TargetServiceAccounts []string  `json:"targetServiceAccounts,omitempty"`
	Priority              int       `json:"priority,omitempty"`
}

// CreateFirewall creates a firewall. One that is there is an error satisfying
// IsConflict.
func (c *NetworksClient) CreateFirewall(ctx context.Context, firewall Firewall) error {
	if _, err := c.at("global/firewalls", firewall.Name, firewall.Network); err != nil {
		return err
	}
	// Google takes a firewall without ranges to mean from or to everywhere.
	if len(firewall.Ranges) == 0 {
		return fmt.Errorf("gcp: firewall %s needs the ranges of the other side", firewall.Name)
	}
	in := firewallWire{Name: firewall.Name, Network: c.networkLink(firewall.Network), Description: firewall.Description, Direction: firewall.Direction,
		Allowed: firewall.Allowed, TargetServiceAccounts: firewall.TargetServiceAccounts, Priority: firewall.Priority}
	switch firewall.Direction {
	case Ingress:
		in.SourceRanges = firewall.Ranges
	case Egress:
		in.DestinationRanges = firewall.Ranges
	default:
		return fmt.Errorf("gcp: firewall %s has an invalid direction %q", firewall.Name, firewall.Direction)
	}
	if len(firewall.Allowed) == 0 {
		in.Denied = []Allowed{{Protocol: "all"}}
	}
	return c.change(ctx, http.MethodPost, c.project+"/global/firewalls", in)
}

// DeleteFirewall deletes a firewall.
func (c *NetworksClient) DeleteFirewall(ctx context.Context, name string) error {
	return c.delete(ctx, "global/firewalls", name)
}
