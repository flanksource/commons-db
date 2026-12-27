package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/flanksource/commons-db/cloud/internal/endpoint"
)

const (
	metadataRoot       = "http://169.254.169.254"
	metadataAPIVersion = "2021-02-01"
	metadataMaxBody    = 1 << 20
)

// Metadata reads the instance metadata service of the virtual machine it runs on.
type Metadata struct {
	client *http.Client
	root   string
}

// NewMetadata builds a metadata client. An empty address is
// http://169.254.169.254.
func NewMetadata(address string) (*Metadata, error) {
	root := strings.TrimRight(address, "/")
	if root == "" {
		root = metadataRoot
	}
	if u, err := url.Parse(root); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.Path != "" {
		return nil, fmt.Errorf("azure: invalid metadata endpoint %q", endpoint.Redact(address))
	}
	// Azure wants no proxy in between.
	transport := &http.Transport{DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext, IdleConnTimeout: 90 * time.Second}
	return &Metadata{client: &http.Client{Timeout: 10 * time.Second, Transport: transport, CheckRedirect: endpoint.NoRedirect}, root: root}, nil
}

func (m *Metadata) get(ctx context.Context, path string, query url.Values, out any) error {
	query.Set("api-version", metadataAPIVersion)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, m.root+path+"?"+query.Encode(), nil)
	if err != nil {
		return fmt.Errorf("azure: %s: %w", path, err)
	}
	request.Header.Set("Metadata", "true")
	response, err := m.client.Do(request)
	if err != nil {
		return fmt.Errorf("azure: %s: %w", path, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, metadataMaxBody))
	if err != nil {
		return fmt.Errorf("azure: %s: reading response: %w", path, err)
	}
	if response.StatusCode != http.StatusOK {
		return &APIError{StatusCode: response.StatusCode, Message: strings.TrimSpace(string(body[:min(len(body), maxErrorBody)]))}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("azure: %s: decoding response: %w", path, err)
	}
	return nil
}

// Instance is what and where a virtual machine is.
type Instance struct {
	// ID is the resource ID of the machine, and VMID the one that Azure gave it for
	// good.
	ID             string `json:"resourceId"`
	VMID           string `json:"vmId"`
	Name           string `json:"name"`
	SubscriptionID string `json:"subscriptionId"`
	ResourceGroup  string `json:"resourceGroupName"`
	Location       string `json:"location"`
	Zone           string `json:"zone"`
	// Interfaces do not say which virtual network they are in: Azure does not tell the
	// machine.
	Interfaces []NetworkInterface `json:"-"`
}

// NetworkInterface connects an instance to a subnet.
type NetworkInterface struct {
	MAC        string
	PrivateIPs []string
	// PublicIPs is empty for a machine behind a load balancer.
	PublicIPs []string
	// Subnets are the CIDRs.
	Subnets []string
}

// Instance reads what and where this machine is.
func (m *Metadata) Instance(ctx context.Context) (*Instance, error) {
	// The two parts by themselves: with everything at once would come what people put
	// in the user data.
	var out Instance
	if err := m.get(ctx, "/metadata/instance/compute", url.Values{}, &out); err != nil {
		return nil, err
	}
	var network struct {
		Interfaces []struct {
			MAC  string `json:"macAddress"`
			IPv4 struct {
				Addresses []struct {
					Private string `json:"privateIpAddress"`
					Public  string `json:"publicIpAddress"`
				} `json:"ipAddress"`
				Subnets []struct{ Address, Prefix string } `json:"subnet"`
			} `json:"ipv4"`
			IPv6 struct {
				Addresses []struct {
					Private string `json:"privateIpAddress"`
				} `json:"ipAddress"`
			} `json:"ipv6"`
		} `json:"interface"`
	}
	if err := m.get(ctx, "/metadata/instance/network", url.Values{}, &network); err != nil {
		return nil, err
	}
	for _, found := range network.Interfaces {
		made := NetworkInterface{MAC: found.MAC}
		for _, address := range found.IPv4.Addresses {
			made.PrivateIPs = append(made.PrivateIPs, address.Private)
			if address.Public != "" {
				made.PublicIPs = append(made.PublicIPs, address.Public)
			}
		}
		for _, address := range found.IPv6.Addresses {
			made.PrivateIPs = append(made.PrivateIPs, address.Private)
		}
		for _, subnet := range found.IPv4.Subnets {
			made.Subnets = append(made.Subnets, subnet.Address+"/"+subnet.Prefix)
		}
		out.Interfaces = append(out.Interfaces, made)
	}
	return &out, nil
}

var nonce = regexp.MustCompile(`^[0-9]{10}$`)

// InstanceProof is a PKCS #7 document in base64, signed by Azure, that proves which
// machine and subscription this is. It has the nonce, of ten digits, that whoever
// wants the proof chose, and lasts six hours.
func (m *Metadata) InstanceProof(ctx context.Context, challenge string) (string, error) {
	if !nonce.MatchString(challenge) {
		return "", fmt.Errorf("azure: the nonce of a proof must be ten digits, got %q", challenge)
	}
	var out struct {
		Signature string `json:"signature"`
	}
	err := m.get(ctx, "/metadata/attested/document", url.Values{"nonce": {challenge}}, &out)
	return out.Signature, err
}
