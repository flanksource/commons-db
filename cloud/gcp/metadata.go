package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/flanksource/commons-db/cloud/internal/endpoint"
)

const (
	metadataRoot = "http://metadata.google.internal"
	metadataPath = "/computeMetadata/v1/"

	// MetadataHostEnv names another metadata server, as host[:port].
	MetadataHostEnv = "GCE_METADATA_HOST"
)

// Metadata reads the metadata server of the virtual machine, or of the GKE pod
// with workload identity, that it runs on.
type Metadata struct {
	client *http.Client
	base   string
}

// NewMetadata builds a metadata client. An empty address is GCE_METADATA_HOST, or
// else http://metadata.google.internal.
func NewMetadata(address string) (*Metadata, error) {
	if address == "" {
		address = metadataRoot
		if host := os.Getenv(MetadataHostEnv); host != "" {
			address = "http://" + host
		}
	}
	root, err := cleanRoot(address)
	if err != nil {
		return nil, err
	}
	// Without a proxy, which would answer for its own machine.
	transport := &http.Transport{DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext, IdleConnTimeout: 90 * time.Second}
	return &Metadata{client: &http.Client{Timeout: 10 * time.Second, Transport: transport, CheckRedirect: endpoint.NoRedirect}, base: root + metadataPath}, nil
}

// Get reads a path such as instance/id. What there is not is an error satisfying
// IsNotFound.
func (m *Metadata) Get(ctx context.Context, path string) (string, error) {
	where, _, _ := strings.Cut(path, "?")
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, m.base+path, nil)
	if err != nil {
		return "", fmt.Errorf("gcp: metadata %s: %w", where, err)
	}
	request.Header.Set("Metadata-Flavor", "Google")
	response, err := m.client.Do(request)
	if err != nil {
		return "", fmt.Errorf("gcp: metadata %s: %w", where, err)
	}
	defer func() { _ = response.Body.Close() }()
	// Whatever else answers at that name, such as a captive portal, does not say so.
	if response.Header.Get("Metadata-Flavor") != "Google" {
		return "", fmt.Errorf("gcp: metadata %s: the answer is not from a metadata server", where)
	}
	if response.StatusCode != http.StatusOK {
		return "", parseAPIError(response.StatusCode, io.LimitReader(response.Body, errorBodyMax))
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return "", fmt.Errorf("gcp: metadata %s: reading response: %w", where, err)
	}
	return string(body), nil
}

// Instance is what and where a virtual machine is.
type Instance struct {
	ProjectID     string
	ProjectNumber string
	ID            string
	// Zone is such as europe-west1-b.
	Zone string
	// ServiceAccount is the email of the account that it runs as, and is empty when it
	// has none. In a GKE pod it can be the name of the cluster's workload identity pool,
	// which is no email.
	ServiceAccount string
	// Interfaces is empty in a GKE pod with workload identity, which is not told.
	Interfaces []NetworkInterface
}

// NetworkInterface connects an instance to a network.
type NetworkInterface struct {
	// Network is projects/<number>/networks/<name>.
	Network    string `json:"network"`
	IP         string `json:"ip"`
	SubnetMask string `json:"subnetmask"`
	Gateway    string `json:"gateway"`
	// AccessConfigs have the public addresses, if there are any.
	AccessConfigs []struct {
		ExternalIP string `json:"externalIp"`
	} `json:"accessConfigs"`
}

// Instance reads what and where this instance is.
func (m *Metadata) Instance(ctx context.Context) (*Instance, error) {
	var out Instance
	var zone, interfaces string
	// One by one: everything at once would have the instance's attributes, where
	// people put secrets.
	for _, value := range []struct {
		path string
		into *string
	}{
		{"project/project-id", &out.ProjectID}, {"project/numeric-project-id", &out.ProjectNumber}, {"instance/id", &out.ID}, {"instance/zone", &zone},
		{"instance/service-accounts/default/email", &out.ServiceAccount}, {"instance/network-interfaces/?recursive=true", &interfaces},
	} {
		got, err := m.Get(ctx, value.path)
		optional := value.into == &out.ServiceAccount || value.into == &interfaces
		if err != nil && (!optional || !IsNotFound(err)) {
			return nil, err
		}
		if value.into == &interfaces && err != nil {
			got = "null"
		}
		*value.into = strings.TrimSpace(got)
	}
	_, out.Zone = cutLast(zone)
	if err := json.Unmarshal([]byte(interfaces), &out.Interfaces); err != nil {
		return nil, fmt.Errorf("gcp: decoding the network interfaces of the instance: %w", err)
	}
	return &out, nil
}

// InstanceToken is an OIDC token, signed by Google, that proves to an audience
// which service account and which machine this is. It lasts an hour.
func (m *Metadata) InstanceToken(ctx context.Context, audience string) (string, error) {
	if audience == "" {
		return "", errors.New("gcp: an instance token needs an audience")
	}
	return m.Get(ctx, "instance/service-accounts/default/identity?"+url.Values{"audience": {audience}, "format": {"full"}}.Encode())
}

// AccessToken is one of the service account that this instance or GKE pod runs as.
// A virtual machine only gives scopes that it was created with.
func (m *Metadata) AccessToken(ctx context.Context, scopes []string) (*oauth2.Token, error) {
	if len(scopes) == 0 {
		return nil, errors.New("gcp: an access token needs scopes")
	}
	body, err := m.Get(ctx, "instance/service-accounts/default/token?"+url.Values{"scopes": {strings.Join(scopes, ",")}}.Encode())
	if err != nil {
		return nil, err
	}
	var out struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		Seconds     int64  `json:"expires_in"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.AccessToken == "" || out.Seconds <= 0 {
		return nil, errors.New("gcp: the answer of the metadata server has no access token that expires")
	}
	return &oauth2.Token{AccessToken: out.AccessToken, TokenType: out.TokenType, Expiry: time.Now().Add(time.Duration(out.Seconds) * time.Second)}, nil
}
