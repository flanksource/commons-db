//go:build !wasm

package connection

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
	"github.com/flanksource/commons-db/cloud/gcp"
	commonsContext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/secret/keeper/jwtissuer"
)

// kmsSigner is a key in a KMS. The public half is read once.
type kmsSigner struct {
	public crypto.PublicKey
	sign   func(ctx context.Context, digest []byte) ([]byte, error)
}

func (s *kmsSigner) Public() crypto.PublicKey { return s.public }
func (s *kmsSigner) Sign(ctx context.Context, digest []byte) ([]byte, error) {
	return s.sign(ctx, digest)
}

// TokenIssuer signs tokens with the key, which is one to sign with: RSA of 2048 bits
// or more, or P-256. It sets the Signer of options.
func (t *AWSKMS) TokenIssuer(ctx commonsContext.Context, options jwtissuer.Options) (*jwtissuer.Issuer, error) {
	session, err := t.Client(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create AWS client: %w", err)
	}
	if options.Signer, err = awsSigner(ctx, session.KMS(), t.KeyID); err != nil {
		return nil, fmt.Errorf("aws kms (key %s): %w", t.KeyID, err)
	}
	return jwtissuer.New(options)
}

func awsSigner(ctx context.Context, client *cloudaws.KMS, keyID string) (jwtissuer.Signer, error) {
	der, err := client.GetPublicKey(ctx, keyID)
	if err != nil {
		return nil, err
	}
	public, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, err
	}
	algorithm := cloudaws.KMSSignES256
	if _, isRSA := public.(*rsa.PublicKey); isRSA {
		algorithm = cloudaws.KMSSignRS256
	}
	return &kmsSigner{public: public, sign: func(ctx context.Context, digest []byte) ([]byte, error) {
		return client.Sign(ctx, cloudaws.KMSSignInput{KeyID: keyID, Digest: digest, Algorithm: algorithm})
	}}, nil
}

// TokenIssuer signs tokens with the key, whose keyID names a version of one to sign
// with, as <key>/cryptoKeyVersions/<number>. It sets the Signer of options.
func (t *GCPKMS) TokenIssuer(ctx commonsContext.Context, options jwtissuer.Options) (*jwtissuer.Issuer, error) {
	tokenSource, err := t.GCPConnection.TokenSource(ctx, gcp.ScopeKMS)
	if err != nil {
		return nil, fmt.Errorf("failed to create GCP oauth2 token: %w", err)
	}
	client, err := gcp.NewKMSClient(gcp.Options{TokenSource: tokenSource})
	if err != nil {
		return nil, fmt.Errorf("failed to create GCP KMS client: %w", err)
	}
	if options.Signer, err = gcpSigner(ctx, client, t.KeyID); err != nil {
		return nil, fmt.Errorf("gcp kms (key %s): %w", t.KeyID, err)
	}
	return jwtissuer.New(options)
}

func gcpSigner(ctx context.Context, client *gcp.KMSClient, version string) (jwtissuer.Signer, error) {
	text, err := client.GetPublicKey(ctx, version)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, errors.New("the public key is not PEM")
	}
	public, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	return &kmsSigner{public: public, sign: func(ctx context.Context, digest []byte) ([]byte, error) {
		return client.Sign(ctx, version, digest)
	}}, nil
}
