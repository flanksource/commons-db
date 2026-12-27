package gcp

import (
	"context"
	"crypto/aes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

var importJobName = regexp.MustCompile(`^projects/(?:-|[a-z0-9][a-z0-9.:-]*)/locations/[a-z0-9-]+/keyRings/[a-zA-Z0-9_-]{1,63}/importJobs/[a-zA-Z0-9_-]{1,63}$`)

// States of an ImportJob, and of a CryptoKeyVersion that is imported.
const (
	ImportJobPending = "PENDING_GENERATION"
	ImportJobActive  = "ACTIVE"
	ImportJobExpired = "EXPIRED"

	VersionEnabled       = "ENABLED"
	VersionPendingImport = "PENDING_IMPORT"
	VersionImportFailed  = "IMPORT_FAILED"
)

const importMethod = "RSA_OAEP_3072_SHA256_AES_256"

// ImportJob has a public key to wrap keys with, whose private half only Cloud KMS
// has. It expires three days after it was created, and cannot be deleted.
type ImportJob struct {
	Name            string `json:"name,omitempty"`
	ImportMethod    string `json:"importMethod"`
	ProtectionLevel string `json:"protectionLevel"`
	State           string `json:"state,omitempty"`
	// ExpireTime is when it can no longer be used.
	ExpireTime *time.Time `json:"expireTime,omitempty"`
	// PublicKey is there once State is ImportJobActive.
	PublicKey *struct {
		PEM string `json:"pem"`
	} `json:"publicKey,omitempty"`
}

// CreateImportJob creates the job of a resource name, <key ring>/importJobs/<id>,
// for keys with a protection level. It can take a while until it is active.
func (k *KMSClient) CreateImportJob(ctx context.Context, name, protectionLevel string) (*ImportJob, error) {
	if !importJobName.MatchString(name) {
		return nil, fmt.Errorf("gcp: invalid import job name %q", name)
	}
	parent, id := cutLast(name)
	var out ImportJob
	if err := k.do(ctx, call{Method: http.MethodPost, URL: withQuery(k.base+"/"+parent, url.Values{"importJobId": {id}}),
		Body: ImportJob{ImportMethod: importMethod, ProtectionLevel: protectionLevel}, Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetImportJob reads a job by its resource name.
func (k *KMSClient) GetImportJob(ctx context.Context, name string) (*ImportJob, error) {
	if !importJobName.MatchString(name) {
		return nil, fmt.Errorf("gcp: invalid import job name %q", name)
	}
	var out ImportJob
	if err := k.do(ctx, call{Method: http.MethodGet, URL: k.base + "/" + name, Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// KeyImport is a key to import.
type KeyImport struct {
	// Key is the resource name of the CryptoKey that gets a version.
	Key string
	// Job is active, and has the protection level of Key.
	Job *ImportJob
	// Algorithm is what the version signs with, such as KeyRS256.
	Algorithm string
	// PKCS8 is the private key, as DER.
	PKCS8 []byte
}

// ImportCryptoKeyVersion makes a key the next version of a CryptoKey. The version
// can be used once GetCryptoKeyVersion has it as VersionEnabled. After an error, it
// may be there all the same: ListCryptoKeyVersions has it then, and GetPublicKey
// tells whose key it is.
func (k *KMSClient) ImportCryptoKeyVersion(ctx context.Context, in KeyImport) (*CryptoKeyVersion, error) {
	if !keyName.MatchString(in.Key) || in.Algorithm == "" || len(in.PKCS8) == 0 {
		return nil, fmt.Errorf("gcp: an import needs a key, an algorithm and a valid key name, got %q", in.Key)
	}
	wrapped, err := in.Job.wrap(in.PKCS8)
	if err != nil {
		return nil, err
	}
	var out CryptoKeyVersion
	body := map[string]any{"importJob": in.Job.Name, "algorithm": in.Algorithm, "wrappedKey": wrapped}
	if err := k.do(ctx, call{Method: http.MethodPost, URL: k.base + "/" + in.Key + "/cryptoKeyVersions:import", Body: body, Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetCryptoKeyVersion reads a version of a key by its resource name.
func (k *KMSClient) GetCryptoKeyVersion(ctx context.Context, name string) (*CryptoKeyVersion, error) {
	if !keyVersionName.MatchString(name) {
		return nil, fmt.Errorf("gcp: invalid key version name %q", name)
	}
	var out CryptoKeyVersion
	if err := k.do(ctx, call{Method: http.MethodGet, URL: k.base + "/" + name, Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListCryptoKeyVersions reads every version of a key, also those that failed or were
// destroyed.
func (k *KMSClient) ListCryptoKeyVersions(ctx context.Context, key string) ([]CryptoKeyVersion, error) {
	if !keyName.MatchString(key) {
		return nil, fmt.Errorf("gcp: invalid key name %q", key)
	}
	var versions []CryptoKeyVersion
	query := url.Values{}
	for {
		var page struct {
			Versions []CryptoKeyVersion `json:"cryptoKeyVersions"`
			Next     string             `json:"nextPageToken"`
		}
		if err := k.do(ctx, call{Method: http.MethodGet, URL: withQuery(k.base+"/"+key+"/cryptoKeyVersions", query), Out: &page}); err != nil {
			return nil, err
		}
		versions = append(versions, page.Versions...)
		if page.Next == "" {
			return versions, nil
		}
		query.Set("pageToken", page.Next)
	}
}

// wrap encrypts a key with a new AES key, and that with the job's public key.
func (j *ImportJob) wrap(key []byte) ([]byte, error) {
	if j == nil || j.State != ImportJobActive || j.PublicKey == nil {
		state := "none"
		if j != nil {
			state = j.State
		}
		return nil, fmt.Errorf("gcp: want an active import job, got one that is %s", state)
	}
	if j.ImportMethod != importMethod {
		return nil, fmt.Errorf("gcp: import job %s wraps with %s, not with %s", j.Name, j.ImportMethod, importMethod)
	}
	block, _ := pem.Decode([]byte(j.PublicKey.PEM))
	if block == nil {
		return nil, fmt.Errorf("gcp: the public key of import job %s is not PEM", j.Name)
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("gcp: the public key of import job %s: %w", j.Name, err)
	}
	public, ok := parsed.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("gcp: the public key of import job %s is a %T, not RSA", j.Name, parsed)
	}
	ephemeral := make([]byte, 32)
	defer clear(ephemeral)
	if _, err := rand.Read(ephemeral); err != nil {
		return nil, err
	}
	head, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, public, ephemeral, nil)
	if err != nil {
		return nil, fmt.Errorf("gcp: wrap the key: %w", err)
	}
	tail, err := wrapPadded(ephemeral, key)
	if err != nil {
		return nil, err
	}
	return append(head, tail...), nil
}

// wrapPadded is the AES key wrap with padding of RFC 5649.
func wrapPadded(kek, key []byte) ([]byte, error) {
	if len(key) == 0 {
		return nil, errors.New("gcp: there is no key to wrap")
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 8+(len(key)+7)/8*8)
	binary.BigEndian.PutUint32(out, 0xA65959A6)
	binary.BigEndian.PutUint32(out[4:], uint32(len(key)))
	copy(out[8:], key)
	if len(out) == aes.BlockSize {
		block.Encrypt(out, out)
		return out, nil
	}
	var b [aes.BlockSize]byte
	copy(b[:8], out)
	step := uint64(0)
	for range 6 {
		for i := 8; i < len(out); i += 8 {
			step++
			copy(b[8:], out[i:i+8])
			block.Encrypt(b[:], b[:])
			copy(out[i:], b[8:])
			binary.BigEndian.PutUint64(b[:8], binary.BigEndian.Uint64(b[:8])^step)
		}
	}
	copy(out, b[:8])
	return out, nil
}
