package azure

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
)

const (
	vaultAPIVersion = "2023-07-01"

	// AlgRS256 is the algorithm of a JWT's RS256.
	AlgRS256 = "RS256"

	// KeyRSA is a key in software, and KeyRSAHSM one in an HSM, which a vault with the
	// premium SKU has.
	KeyRSA    = "RSA"
	KeyRSAHSM = "RSA-HSM"
)

// KeyVault holds keys and secrets.
type KeyVault struct {
	ResourceRef
	Location string
	TenantID string
	// Premium has keys in an HSM.
	Premium bool
	// PublicAccess lets it be reached from the internet, by those who have a role.
	PublicAccess bool
}

// PutKeyVault creates a key vault, or replaces its settings, and returns its URL.
// Role assignments alone say who can use it. What is deleted from it stays for 90
// days, during which nobody can remove it for good, and this cannot be turned off
// again. Azure refuses that for a vault that was created with fewer days.
func (c *ResourceManagerClient) PutKeyVault(ctx context.Context, vault KeyVault) (string, error) {
	if vault.ResourceGroup == "" || vault.Name == "" || vault.Location == "" || vault.TenantID == "" {
		return "", fmt.Errorf("azure: a key vault needs a resource group, a name, a location and a tenant, got %+v", vault)
	}
	sku, access := "standard", "Disabled"
	if vault.Premium {
		sku = "premium"
	}
	if vault.PublicAccess {
		access = "Enabled"
	}
	id := c.group(vault.ResourceGroup) + "/providers/Microsoft.KeyVault/vaults/" + url.PathEscape(vault.Name)
	_, err := c.put(ctx, id, vaultAPIVersion, map[string]any{"location": vault.Location, "properties": map[string]any{
		"tenantId": vault.TenantID, "sku": map[string]string{"family": "A", "name": sku}, "publicNetworkAccess": access,
		"accessPolicies":          []any{},
		"enableRbacAuthorization": true, "enableSoftDelete": true, "softDeleteRetentionInDays": 90, "enablePurgeProtection": true,
	}})
	if err != nil {
		return "", err
	}
	var out struct {
		Properties struct {
			URL string `json:"vaultUri"`
		} `json:"properties"`
	}
	err = c.do(ctx, resource{method: http.MethodGet, id: id, version: vaultAPIVersion, out: &out})
	return out.Properties.URL, err
}

// VaultKey is a version of an RSA key that never leaves the vault.
type VaultKey struct {
	Name    string
	Version string
	Public  rsa.PublicKey
}

type keyBundle struct {
	Key struct {
		ID       string `json:"kid"`
		Modulus  string `json:"n"`
		Exponent string `json:"e"`
	} `json:"key"`
}

func (b keyBundle) key() (*VaultKey, error) {
	parts := strings.Split(b.Key.ID, "/")
	n, errN := base64.RawURLEncoding.DecodeString(b.Key.Modulus)
	e, errE := base64.RawURLEncoding.DecodeString(b.Key.Exponent)
	if len(parts) < 3 || errors.Join(errN, errE) != nil || len(n) == 0 || len(e) == 0 || len(e) > 4 {
		return nil, fmt.Errorf("azure: %q is not an RSA key", b.Key.ID)
	}
	return &VaultKey{Name: parts[len(parts)-2], Version: parts[len(parts)-1], Public: rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}}, nil
}

// CreateSigningKey creates an RSA key of 2048 bits that can only sign and verify. A
// name that is there gets a new version, which becomes the one that is used, so look
// with GetKey first.
func (c *KeyVaultClient) CreateSigningKey(ctx context.Context, name, keyType string) (*VaultKey, error) {
	if name == "" || keyType != KeyRSA && keyType != KeyRSAHSM {
		return nil, fmt.Errorf("azure: a signing key needs a name and the type %s or %s, got %q", KeyRSA, KeyRSAHSM, keyType)
	}
	var out keyBundle
	in := map[string]any{"kty": keyType, "key_size": 2048, "key_ops": []string{"sign", "verify"}}
	if err := postJSON(ctx, c.once, c.vault+"/keys/"+url.PathEscape(name)+"/create", url.Values{"api-version": {keyVaultAPIVersion}}, in, &out); err != nil {
		return nil, err
	}
	return out.key()
}

// GetKey reads the newest version of an RSA key.
func (c *KeyVaultClient) GetKey(ctx context.Context, name string) (*VaultKey, error) {
	if name == "" {
		return nil, errors.New("azure: key name is required")
	}
	address := c.vault + "/keys/" + url.PathEscape(name)
	resp, err := c.client.R(ctx).Header("Accept", "application/json").QueryParam("api-version", keyVaultAPIVersion).Get(address)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", address, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if !resp.IsOK() {
		return nil, newAPIError(resp)
	}
	var out keyBundle
	if err := resp.Into(&out); err != nil {
		return nil, fmt.Errorf("decoding response from %s: %w", address, err)
	}
	return out.key()
}

// Sign signs op.Value, which is a digest of the message by the hash of
// op.Algorithm, such as SHA-256 for AlgRS256.
func (c *KeyVaultClient) Sign(ctx context.Context, op KeyOperation) ([]byte, error) {
	return c.operate(ctx, "sign", op)
}
