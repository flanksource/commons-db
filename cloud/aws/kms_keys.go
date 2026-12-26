package aws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Key usages and specs to create a KMSKey with. KMS has more.
const (
	KMSEncryptDecrypt = "ENCRYPT_DECRYPT"
	KMSSignVerify     = "SIGN_VERIFY"

	KMSSymmetric = "SYMMETRIC_DEFAULT"
	KMSRSA2048   = "RSA_2048"
	KMSECP256    = "ECC_NIST_P256"

	// KMSSignRS256 is the algorithm of a JWT's RS256, and KMSSignES256 that of ES256,
	// whose signatures KMS returns in DER where a JWT has them raw.
	KMSSignRS256 = "RSASSA_PKCS1_V1_5_SHA_256"
	KMSSignES256 = "ECDSA_SHA_256"
)

// KMSKey is a key that never leaves KMS.
type KMSKey struct {
	// ID, ARN and State are set by KMS.
	ID    string `json:"KeyId"`
	ARN   string `json:"Arn"`
	State string `json:"KeyState"`

	Description string `json:"Description"`
	// Usage is KMSEncryptDecrypt when it is empty, and Spec KMSSymmetric.
	Usage string `json:"KeyUsage"`
	Spec  string `json:"KeySpec"`
}

// CreateKeyOptions are what CreateKey sets besides the key itself.
type CreateKeyOptions struct {
	// Policy says who can use and administer the key. Without one, it is up to the
	// account's IAM policies. KMS refuses one that would shut out its own author.
	Policy *PolicyDocument
	Tags   Tags
}

// CreateKey creates a key. It costs money each month until it is deleted.
func (c *KMS) CreateKey(ctx context.Context, key KMSKey, options CreateKeyOptions) (*KMSKey, error) {
	type tag struct{ TagKey, TagValue string }
	in := struct {
		Description string `json:",omitempty"`
		KeyUsage    string `json:",omitempty"`
		KeySpec     string `json:",omitempty"`
		Policy      string `json:",omitempty"`
		Tags        []tag  `json:",omitempty"`
	}{Description: key.Description, KeyUsage: key.Usage, KeySpec: key.Spec}
	if options.Policy != nil {
		policy, err := json.Marshal(options.Policy)
		if err != nil {
			return nil, fmt.Errorf("aws kms CreateKey: %w", err)
		}
		in.Policy = string(policy)
	}
	for _, t := range options.Tags {
		in.Tags = append(in.Tags, tag{t.Key, t.Value})
	}
	var out struct{ KeyMetadata KMSKey }
	if err := c.creating.jsonRPC(ctx, kmsProtocol, "CreateKey", in, &out); err != nil {
		return nil, err
	}
	return &out.KeyMetadata, nil
}

type kmsKeyInput struct {
	KeyID string `json:"KeyId"`
}

// DescribeKey reads a key by its ID, ARN or alias, such as alias/telltale.
func (c *KMS) DescribeKey(ctx context.Context, id string) (*KMSKey, error) {
	var out struct{ KeyMetadata KMSKey }
	if err := c.svc.jsonRPC(ctx, kmsProtocol, "DescribeKey", kmsKeyInput{id}, &out); err != nil {
		return nil, err
	}
	return &out.KeyMetadata, nil
}

// CreateAlias names a key. A name that is there is an error satisfying
// IsAlreadyExists.
func (c *KMS) CreateAlias(ctx context.Context, alias, keyID string) error {
	if !strings.HasPrefix(alias, "alias/") {
		return fmt.Errorf("aws kms CreateAlias: %q does not start with alias/", alias)
	}
	return c.svc.jsonRPC(ctx, kmsProtocol, "CreateAlias", struct {
		AliasName   string
		TargetKeyID string `json:"TargetKeyId"`
	}{alias, keyID}, nil)
}

// EnableKeyRotation gives a symmetric key new material each year. What was
// encrypted before can still be decrypted.
func (c *KMS) EnableKeyRotation(ctx context.Context, keyID string) error {
	return c.svc.jsonRPC(ctx, kmsProtocol, "EnableKeyRotation", kmsKeyInput{keyID}, nil)
}

// ScheduleKeyDeletion deletes a key after 7 to 30 days. What it encrypted is then
// lost for good.
func (c *KMS) ScheduleKeyDeletion(ctx context.Context, keyID string, days int) error {
	if days < 7 || days > 30 {
		return fmt.Errorf("aws kms ScheduleKeyDeletion: want 7 to 30 days, got %d", days)
	}
	return c.svc.jsonRPC(ctx, kmsProtocol, "ScheduleKeyDeletion", struct {
		KeyID               string `json:"KeyId"`
		PendingWindowInDays int
	}{keyID, days}, nil)
}

// GetPublicKey returns the public half of an asymmetric key, as DER that
// x509.ParsePKIXPublicKey reads.
func (c *KMS) GetPublicKey(ctx context.Context, keyID string) ([]byte, error) {
	var out struct{ PublicKey []byte }
	if err := c.svc.jsonRPC(ctx, kmsProtocol, "GetPublicKey", kmsKeyInput{keyID}, &out); err != nil {
		return nil, err
	}
	return out.PublicKey, nil
}

// KMSSignInput is a digest to sign.
type KMSSignInput struct {
	KeyID string
	// Digest is a hash of the message, by the function that Algorithm names.
	Digest    []byte
	Algorithm string
}

// Sign signs a digest with a KMSSignVerify key.
func (c *KMS) Sign(ctx context.Context, in KMSSignInput) ([]byte, error) {
	if len(in.Digest) == 0 || in.Algorithm == "" {
		return nil, errors.New("aws kms Sign: a digest and an algorithm are required")
	}
	var out struct{ Signature []byte }
	err := c.svc.jsonRPC(ctx, kmsProtocol, "Sign", struct {
		KeyID            string `json:"KeyId"`
		Message          []byte
		MessageType      string
		SigningAlgorithm string
	}{in.KeyID, in.Digest, "DIGEST", in.Algorithm}, &out)
	if err != nil {
		return nil, err
	}
	return out.Signature, nil
}
