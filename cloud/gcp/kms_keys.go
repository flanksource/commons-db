package gcp

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"
)

var (
	keyRingName    = regexp.MustCompile(`^projects/(?:-|[a-z0-9][a-z0-9.:-]*)/locations/[a-z0-9-]+/keyRings/[a-zA-Z0-9_-]{1,63}$`)
	keyName        = regexp.MustCompile(`^projects/(?:-|[a-z0-9][a-z0-9.:-]*)/locations/[a-z0-9-]+/keyRings/[a-zA-Z0-9_-]{1,63}/cryptoKeys/[a-zA-Z0-9_-]{1,63}$`)
	keyVersionName = regexp.MustCompile(`^projects/(?:-|[a-z0-9][a-z0-9.:-]*)/locations/[a-z0-9-]+/keyRings/[a-zA-Z0-9_-]{1,63}/cryptoKeys/[a-zA-Z0-9_-]{1,63}/cryptoKeyVersions/[0-9]+$`)
)

// Purposes, algorithms and protection levels to create a CryptoKey with. Cloud KMS
// has more.
const (
	KeyEncryptDecrypt = "ENCRYPT_DECRYPT"
	KeySign           = "ASYMMETRIC_SIGN"

	// KeyRS256 is the algorithm of a JWT's RS256, and KeyES256 that of ES256, whose
	// signatures come in DER where a JWT has them raw.
	KeyRS256 = "RSA_SIGN_PKCS1_2048_SHA256"
	KeyES256 = "EC_SIGN_P256_SHA256"

	KeySoftware = "SOFTWARE"
	KeyHSM      = "HSM"
)

// CreateKeyRing creates the key ring of a resource name,
// projects/<project>/locations/<location>/keyRings/<id>. One that is there is an
// error satisfying IsConflict.
func (k *KMSClient) CreateKeyRing(ctx context.Context, name string) error {
	if !keyRingName.MatchString(name) {
		return fmt.Errorf("gcp: invalid key ring name %q", name)
	}
	parent, id := cutLast(name)
	return k.do(ctx, call{Method: http.MethodPost, URL: withQuery(k.base+"/"+parent, url.Values{"keyRingId": {id}}), Body: struct{}{}})
}

// CryptoKey is a key that never leaves Cloud KMS.
type CryptoKey struct {
	// Name is <key ring>/cryptoKeys/<id>.
	Name string `json:"name,omitempty"`
	// Purpose is KeyEncryptDecrypt or KeySign.
	Purpose string `json:"purpose"`
	// Primary is the version that encrypts, and is set by Cloud KMS. A key to sign
	// with has none: its versions are <name>/cryptoKeyVersions/<number>, from 1.
	Primary *CryptoKeyVersion `json:"primary,omitempty"`
	// Template is what its versions are made like. An empty one leaves it to Cloud KMS
	// for a key that encrypts, and is not enough for one that signs.
	Template *CryptoKeyVersion `json:"versionTemplate,omitempty"`
	// RotationPeriod is such as 7776000s, and needs NextRotationTime. Only a key that
	// encrypts can have it.
	RotationPeriod   string     `json:"rotationPeriod,omitempty"`
	NextRotationTime *time.Time `json:"nextRotationTime,omitempty"`
	// ImportOnly makes a key whose versions are all imported. It has none at first.
	ImportOnly bool `json:"importOnly,omitempty"`
}

// CryptoKeyVersion is the material of a CryptoKey.
type CryptoKeyVersion struct {
	Name            string `json:"name,omitempty"`
	State           string `json:"state,omitempty"`
	Algorithm       string `json:"algorithm,omitempty"`
	ProtectionLevel string `json:"protectionLevel,omitempty"`
	// ImportFailureReason is there when State is VersionImportFailed.
	ImportFailureReason string `json:"importFailureReason,omitempty"`
}

// CreateCryptoKey creates the key that key.Name names, with a first version unless
// it is ImportOnly. One
// that is there is an error satisfying IsConflict, and the name of one that was
// deleted can never be used again.
func (k *KMSClient) CreateCryptoKey(ctx context.Context, key CryptoKey) (*CryptoKey, error) {
	if !keyName.MatchString(key.Name) || key.Purpose == "" {
		return nil, fmt.Errorf("gcp: a key needs a purpose and a valid name, got %+v", key)
	}
	parent, id := cutLast(key.Name)
	key.Name, key.Primary = "", nil
	query := url.Values{"cryptoKeyId": {id}}
	if key.ImportOnly {
		query.Set("skipInitialVersionCreation", "true")
	}
	var out CryptoKey
	if err := k.do(ctx, call{Method: http.MethodPost, URL: withQuery(k.base+"/"+parent, query), Body: key, Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetCryptoKey reads a key by its resource name.
func (k *KMSClient) GetCryptoKey(ctx context.Context, name string) (*CryptoKey, error) {
	if !keyName.MatchString(name) {
		return nil, fmt.Errorf("gcp: invalid key name %q", name)
	}
	var out CryptoKey
	if err := k.do(ctx, call{Method: http.MethodGet, URL: k.base + "/" + name, Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetKeyPolicy reads who can use a key.
func (k *KMSClient) GetKeyPolicy(ctx context.Context, name string) (*Policy, error) {
	if !keyName.MatchString(name) {
		return nil, fmt.Errorf("gcp: invalid key name %q", name)
	}
	var out Policy
	query := url.Values{"options.requestedPolicyVersion": {fmt.Sprint(policyVersion)}}
	if err := k.do(ctx, call{Method: http.MethodGet, URL: withQuery(k.base+"/"+name+":getIamPolicy", query), Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetKeyPolicy replaces who can use a key. It fails with a conflict when somebody
// changed the policy since it was read.
func (k *KMSClient) SetKeyPolicy(ctx context.Context, name string, policy Policy) error {
	if !keyName.MatchString(name) {
		return fmt.Errorf("gcp: invalid key name %q", name)
	}
	return k.setPolicy(ctx, k.base+"/"+name, policy)
}

// GetPublicKey returns the public half of a version of a KeySign key, as PEM.
func (k *KMSClient) GetPublicKey(ctx context.Context, version string) (string, error) {
	if !keyVersionName.MatchString(version) {
		return "", fmt.Errorf("gcp: invalid key version name %q", version)
	}
	var out struct {
		PEM string `json:"pem"`
	}
	err := k.do(ctx, call{Method: http.MethodGet, URL: k.base + "/" + version + "/publicKey", Out: &out})
	return out.PEM, err
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

func checksum(data []byte) string {
	return strconv.FormatUint(uint64(crc32.Checksum(data, castagnoli)), 10)
}

// Sign signs a SHA-256 digest with a version of a KeySign key.
func (k *KMSClient) Sign(ctx context.Context, version string, digest []byte) ([]byte, error) {
	if !keyVersionName.MatchString(version) {
		return nil, fmt.Errorf("gcp: invalid key version name %q", version)
	}
	if len(digest) != 32 {
		return nil, fmt.Errorf("gcp: want a SHA-256 digest of 32 bytes to sign, got %d", len(digest))
	}
	var out struct {
		Signature       []byte `json:"signature"`
		SignatureCRC32C string `json:"signatureCrc32c"`
		VerifiedDigest  bool   `json:"verifiedDigestCrc32c"`
	}
	in := map[string]any{"digest": map[string][]byte{"sha256": digest}, "digestCrc32c": checksum(digest)}
	if err := k.do(ctx, call{Method: http.MethodPost, URL: k.base + "/" + version + ":asymmetricSign", Body: in, Out: &out}); err != nil {
		return nil, err
	}
	if !out.VerifiedDigest || out.SignatureCRC32C != checksum(out.Signature) {
		return nil, errors.New("gcp: the digest or its signature was damaged on the way")
	}
	return out.Signature, nil
}
