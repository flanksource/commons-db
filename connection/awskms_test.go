package connection

import (
	gocontext "context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
)

var _ = Describe("AWSKMS endpoint", func() {
	ctx := context.NewContext(gocontext.Background())
	var server *httptest.Server
	var calls []string

	BeforeEach(func() {
		calls = nil
		// It encrypts by base64 alone.
		server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls = append(calls, r.Header.Get("X-Amz-Target"))
			var in struct{ Plaintext, CiphertextBlob []byte }
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			out := map[string][]byte{"CiphertextBlob": []byte(base64.StdEncoding.EncodeToString(in.Plaintext))}
			if in.CiphertextBlob != nil {
				plaintext, err := base64.StdEncoding.DecodeString(string(in.CiphertextBlob))
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				out = map[string][]byte{"Plaintext": plaintext}
			}
			_ = json.NewEncoder(w).Encode(out)
		}))
		DeferCleanup(server.Close)
	})

	It("is where the keeper of a stored connection encrypts and decrypts", func() {
		var kms AWSKMS
		kms.FromModel(models.Connection{
			Type: models.ConnectionTypeAWSKMS, URL: server.URL, Username: "id", Password: "secret", InsecureTLS: true,
			Properties: map[string]string{"region": "test-1", "keyID": "alias/catalog"},
		})
		keeper, err := kms.SecretKeeper(ctx)
		Expect(err).NotTo(HaveOccurred())
		sealed, err := keeper.Encrypt(ctx, []byte("a data key"))
		Expect(err).NotTo(HaveOccurred())
		Expect(keeper.Decrypt(ctx, sealed)).To(Equal([]byte("a data key")))
		Expect(calls).To(Equal([]string{"TrentService.Encrypt", "TrentService.Decrypt"}))
	})

	It("keeps TLS verification on", func() {
		kms := AWSKMS{KeyID: "alias/catalog", AWSConnection: AWSConnection{Region: "test-1", Endpoint: server.URL}}
		kms.AccessKey.ValueStatic, kms.SecretKey.ValueStatic = "id", "secret"
		keeper, err := kms.SecretKeeper(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = keeper.Encrypt(ctx, []byte("a data key"))
		Expect(err).To(MatchError(ContainSubstring("certificate")))
		Expect(calls).To(BeEmpty())
	})

	It("is refused when it is no address", func() {
		kms := AWSKMS{KeyID: "alias/catalog", AWSConnection: AWSConnection{Region: "test-1", Endpoint: "kms.internal"}}
		kms.AccessKey.ValueStatic, kms.SecretKey.ValueStatic = "id", "secret"
		_, err := kms.SecretKeeper(ctx)
		Expect(err).To(MatchError(ContainSubstring("invalid aws endpoint")))
	})
})
