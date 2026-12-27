package aws

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/commons-db/cloud/internal/endpoint"
)

const (
	metadataEndpoint = "http://169.254.169.254"
	metadataTokenTTL = 6 * time.Hour
	metadataMaxBody  = 1 << 20

	metadataIdleTimeout = 90 * time.Second

	metadataTokenHeader    = "X-aws-ec2-metadata-token"
	metadataTokenTTLHeader = "X-aws-ec2-metadata-token-ttl-seconds"
)

// Metadata reads the instance metadata service of the EC2 instance it runs on. It
// speaks IMDSv2 only: without a session token it reads nothing.
type Metadata struct {
	client   *http.Client
	endpoint string

	mu      sync.Mutex
	token   string
	expires time.Time
}

// NewMetadata builds a metadata client. An empty address is
// AWS_EC2_METADATA_SERVICE_ENDPOINT, or else http://169.254.169.254.
func NewMetadata(address string) (*Metadata, error) {
	base, err := normalizeEndpoint(strings.TrimRight(firstNonEmpty(address, os.Getenv("AWS_EC2_METADATA_SERVICE_ENDPOINT"), metadataEndpoint), "/"))
	if err != nil {
		return nil, err
	}
	// Without a proxy, which would answer for its own instance.
	transport := &http.Transport{DialContext: (&net.Dialer{Timeout: time.Second}).DialContext, IdleConnTimeout: metadataIdleTimeout}
	return &Metadata{client: &http.Client{Timeout: 5 * time.Second, Transport: transport, CheckRedirect: endpoint.NoRedirect}, endpoint: base}, nil
}

// Get reads a path such as /latest/meta-data/instance-id. What an instance does
// not have is an error satisfying IsNotFound.
func (m *Metadata) Get(ctx context.Context, path string) (string, error) {
	// Without the slash it could be the rest of another host's name.
	if !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("aws imds: the path %q does not start with /", path)
	}
	token, err := m.session(ctx, "")
	if err != nil {
		return "", err
	}
	body, status, err := m.read(ctx, path, token)
	if err == nil && status == http.StatusUnauthorized {
		if token, err = m.session(ctx, token); err != nil {
			return "", err
		}
		body, status, err = m.read(ctx, path, token)
	}
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", &APIError{Service: "imds", Operation: path, StatusCode: status}
	}
	return body, nil
}

func (m *Metadata) read(ctx context.Context, path, token string) (string, int, error) {
	return m.send(ctx, http.MethodGet, path, map[string]string{metadataTokenHeader: token})
}

// session is a session token other than refused.
func (m *Metadata) session(ctx context.Context, refused string) (string, error) {
	if strings.EqualFold(os.Getenv("AWS_EC2_METADATA_DISABLED"), "true") {
		return "", fmt.Errorf("aws imds: disabled by AWS_EC2_METADATA_DISABLED")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.token != "" && m.token != refused && time.Now().Before(m.expires) {
		return m.token, nil
	}
	token, status, err := m.send(ctx, http.MethodPut, "/latest/api/token", map[string]string{metadataTokenTTLHeader: fmt.Sprint(int(metadataTokenTTL.Seconds()))})
	if err != nil {
		return "", err
	}
	if status != http.StatusOK || token == "" {
		return "", fmt.Errorf("aws imds: no IMDSv2 session token: %w", &APIError{Service: "imds", Operation: "token", StatusCode: status})
	}
	m.token, m.expires = token, time.Now().Add(metadataTokenTTL-time.Minute)
	return token, nil
}

func (m *Metadata) send(ctx context.Context, method, path string, headers map[string]string) (string, int, error) {
	request, err := http.NewRequestWithContext(ctx, method, m.endpoint+path, nil)
	if err != nil {
		return "", 0, fmt.Errorf("aws imds %s: %w", path, err)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := m.client.Do(request)
	if err != nil {
		return "", 0, fmt.Errorf("aws imds %s: %w", path, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, metadataMaxBody))
	if err != nil {
		return "", 0, fmt.Errorf("aws imds %s: reading response: %w", path, err)
	}
	return string(body), response.StatusCode, nil
}

// Instance is what an EC2 instance is.
type Instance struct {
	AccountID        string `json:"accountId"`
	Region           string `json:"region"`
	AvailabilityZone string `json:"availabilityZone"`
	InstanceID       string `json:"instanceId"`
	InstanceType     string `json:"instanceType"`
	ImageID          string `json:"imageId"`
	PrivateIP        string `json:"privateIp"`
}

// Instance reads the identity of this instance.
func (m *Metadata) Instance(ctx context.Context) (*Instance, error) {
	document, err := m.Get(ctx, "/latest/dynamic/instance-identity/document")
	if err != nil {
		return nil, err
	}
	var out Instance
	if err := json.Unmarshal([]byte(document), &out); err != nil {
		return nil, fmt.Errorf("aws imds: decoding the instance identity document: %w", err)
	}
	return &out, nil
}

// InstanceProof lets somebody else check what an instance is.
type InstanceProof struct {
	// Document is the JSON of an Instance, byte for byte as it was signed.
	Document string
	// PKCS7 is its RSA-2048 signature by AWS, in base64 without a PEM header. It is
	// checked with the certificate that AWS publishes for the region.
	PKCS7 string
}

// InstanceProof reads the signed identity of this instance. It neither expires nor
// names who it is for, so whoever has a copy can present it.
func (m *Metadata) InstanceProof(ctx context.Context) (*InstanceProof, error) {
	document, err := m.Get(ctx, "/latest/dynamic/instance-identity/document")
	if err != nil {
		return nil, err
	}
	signature, err := m.Get(ctx, "/latest/dynamic/instance-identity/rsa2048")
	if err != nil {
		return nil, err
	}
	return &InstanceProof{Document: document, PKCS7: signature}, nil
}

// Network is where an instance is, by its first network interface. Addresses of a
// kind that the interface does not have are empty.
type Network struct {
	VPCID            string
	VPCCIDRs         []string
	VPCIPv6CIDRs     []string
	SubnetID         string
	SubnetCIDR       string
	SubnetIPv6CIDRs  []string
	SecurityGroupIDs []string
	PrivateIPs       []string
	IPv6s            []string
	// PublicIPs is empty for an instance that has none.
	PublicIPs []string
}

// Network reads where this instance is.
func (m *Metadata) Network(ctx context.Context) (*Network, error) {
	mac, err := m.Get(ctx, "/latest/meta-data/mac")
	if err != nil {
		return nil, err
	}
	root := "/latest/meta-data/network/interfaces/macs/" + url.PathEscape(strings.TrimSpace(mac)) + "/"
	values := map[string][]string{}
	required := map[string]bool{"vpc-id": true, "subnet-id": true, "security-group-ids": true}
	for _, name := range []string{"vpc-id", "vpc-ipv4-cidr-blocks", "vpc-ipv6-cidr-blocks", "subnet-id", "subnet-ipv4-cidr-block", "subnet-ipv6-cidr-blocks",
		"security-group-ids", "local-ipv4s", "public-ipv4s", "ipv6s"} {
		value, err := m.Get(ctx, root+name)
		if err != nil && (required[name] || !IsNotFound(err)) {
			return nil, err
		}
		values[name] = strings.Fields(value)
	}
	return &Network{
		VPCID: strings.Join(values["vpc-id"], ""), VPCCIDRs: values["vpc-ipv4-cidr-blocks"], VPCIPv6CIDRs: values["vpc-ipv6-cidr-blocks"],
		SubnetID: strings.Join(values["subnet-id"], ""), SubnetCIDR: strings.Join(values["subnet-ipv4-cidr-block"], ""), SubnetIPv6CIDRs: values["subnet-ipv6-cidr-blocks"],
		SecurityGroupIDs: values["security-group-ids"], PrivateIPs: values["local-ipv4s"], PublicIPs: values["public-ipv4s"], IPv6s: values["ipv6s"],
	}, nil
}
