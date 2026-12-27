package connection

import (
	gocontext "context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/cloud/gcp"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/secret/keeper"
	"github.com/flanksource/commons-db/secret/keeper/jwtissuer"
)

var _ = Describe("a token issuer with a key in a KMS", func() {
	ctx := context.NewContext(gocontext.Background())
	rsaKey, rsaErr := rsa.GenerateKey(rand.Reader, 2048)
	ecKey, ecErr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	request := keeper.TokenRequest{Subject: "deploy", Audience: "sts.amazonaws.com", Lifetime: time.Minute}
	options := jwtissuer.Options{Issuer: "https://tokens.example.com"}
	BeforeEach(func() { Expect([]error{rsaErr, ecErr}).To(HaveEach(BeNil())) })

	verify := func(issuer *jwtissuer.Issuer, key crypto.Signer, algorithm string) {
		GinkgoHelper()
		token, err := issuer.Issue(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		_, err = jwt.Parse(token.Value, func(*jwt.Token) (any, error) { return key.Public(), nil }, jwt.WithValidMethods([]string{algorithm}), jwt.WithIssuer(options.Issuer))
		Expect(err).NotTo(HaveOccurred())
	}

	DescribeTable("signs with AWS KMS", func(pick func() crypto.Signer, algorithm, method string) {
		key := pick()
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				KeyId, MessageType, SigningAlgorithm string
				Message                              []byte
			}
			if json.NewDecoder(r.Body).Decode(&in) != nil || in.KeyId != "alias/tokens" {
				http.Error(w, "no such key", http.StatusBadRequest)
				return
			}
			if r.Header.Get("X-Amz-Target") == "TrentService.GetPublicKey" {
				der, _ := x509.MarshalPKIXPublicKey(key.Public())
				_ = json.NewEncoder(w).Encode(map[string][]byte{"PublicKey": der})
				return
			}
			if in.MessageType != "DIGEST" || in.SigningAlgorithm != algorithm {
				http.Error(w, "InvalidKeyUsageException", http.StatusBadRequest)
				return
			}
			signature, _ := key.Sign(rand.Reader, in.Message, crypto.SHA256)
			_ = json.NewEncoder(w).Encode(map[string][]byte{"Signature": signature})
		}))
		DeferCleanup(server.Close)
		kms := AWSKMS{KeyID: "alias/tokens", AWSConnection: AWSConnection{Region: "test-1", Endpoint: server.URL, SkipTLSVerify: true}}
		kms.AccessKey.ValueStatic, kms.SecretKey.ValueStatic = "id", "secret"
		issuer, err := kms.TokenIssuer(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		verify(issuer, key, method)
	},
		Entry("RSA", func() crypto.Signer { return rsaKey }, "RSASSA_PKCS1_V1_5_SHA_256", "RS256"),
		Entry("P-256", func() crypto.Signer { return ecKey }, "ECDSA_SHA_256", "ES256"),
	)

	It("signs with a version of a key in Google Cloud KMS", func() {
		const version = "projects/acme/locations/global/keyRings/r/cryptoKeys/tokens/cryptoKeyVersions/1"
		sum := func(data []byte) string {
			return strconv.FormatUint(uint64(crc32.Checksum(data, crc32.MakeTable(crc32.Castagnoli))), 10)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch strings.TrimPrefix(r.URL.Path, "/v1/"+version) {
			case "/publicKey":
				der, _ := x509.MarshalPKIXPublicKey(ecKey.Public())
				_ = json.NewEncoder(w).Encode(map[string]string{"pem": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))})
			case ":asymmetricSign":
				var in struct{ Digest struct{ SHA256 []byte } }
				_ = json.NewDecoder(r.Body).Decode(&in)
				signature, _ := ecKey.Sign(rand.Reader, in.Digest.SHA256, crypto.SHA256)
				_ = json.NewEncoder(w).Encode(map[string]any{"signature": signature, "signatureCrc32c": sum(signature), "verifiedDigestCrc32c": true})
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(server.Close)
		client, err := gcp.NewKMSClient(gcp.Options{Endpoint: server.URL})
		Expect(err).NotTo(HaveOccurred())
		withKey := options
		withKey.Signer, err = gcpSigner(ctx, client, version)
		Expect(err).NotTo(HaveOccurred())
		issuer, err := jwtissuer.New(withKey)
		Expect(err).NotTo(HaveOccurred())
		verify(issuer, ecKey, "ES256")

		_, err = gcpSigner(ctx, client, strings.TrimSuffix(version, "/cryptoKeyVersions/1"))
		Expect(err).To(MatchError(ContainSubstring("invalid key version name")))
	})
})
