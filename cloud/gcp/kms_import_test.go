package gcp_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/cloud/gcp"
)

var _ = Describe("Importing a key", func() {
	const (
		ring    = "projects/p/locations/europe-west1/keyRings/access"
		key     = ring + "/cryptoKeys/app"
		job     = ring + "/importJobs/first"
		version = key + "/cryptoKeyVersions/1"
	)
	var (
		api     *fakeAPI
		answers map[string]string
		client  *gcp.KMSClient
	)
	BeforeEach(func() {
		answers = map[string]string{}
		api = newFakeAPI(func(w http.ResponseWriter, r *http.Request, _ []byte) {
			answer, ok := answers[r.Method+" "+r.URL.Path]
			if !ok {
				answer = `{}`
			}
			writeJSON(w, 200, answer)
		})
		DeferCleanup(api.Close)
		var err error
		client, err = gcp.NewKMSClient(options(api))
		Expect(err).NotTo(HaveOccurred())
	})

	It("creates a key without a version, for imported ones only", func(ctx SpecContext) {
		_, err := client.CreateCryptoKey(ctx, gcp.CryptoKey{Name: key, Purpose: gcp.KeySign, ImportOnly: true,
			Template: &gcp.CryptoKeyVersion{Algorithm: gcp.KeyRS256, ProtectionLevel: gcp.KeyHSM}})
		Expect(err).NotTo(HaveOccurred())
		Expect(api.Requests()[0].Query).To(HaveKeyWithValue("skipInitialVersionCreation", []string{"true"}))
		Expect(jsonBody(api.Requests()[0])).To(HaveKeyWithValue("importOnly", true))
	})

	It("wraps the key for the job, so that only Cloud KMS can read it", func(ctx SpecContext) {
		wrapping, err := rsa.GenerateKey(rand.Reader, 3072)
		Expect(err).NotTo(HaveOccurred())
		public, err := x509.MarshalPKIXPublicKey(&wrapping.PublicKey)
		Expect(err).NotTo(HaveOccurred())
		active, err := json.Marshal(map[string]any{"name": job, "state": gcp.ImportJobActive, "importMethod": "RSA_OAEP_3072_SHA256_AES_256", "protectionLevel": gcp.KeyHSM,
			"publicKey": map[string]string{"pem": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}))}})
		Expect(err).NotTo(HaveOccurred())
		answers["POST /v1/"+ring+"/importJobs"] = `{"name":"` + job + `","state":"PENDING_GENERATION"}`
		answers["GET /v1/"+job] = string(active)
		answers["POST /v1/"+key+"/cryptoKeyVersions:import"] = `{"name":"` + version + `","state":"PENDING_IMPORT"}`
		answers["GET /v1/"+version] = `{"name":"` + version + `","state":"IMPORT_FAILED","importFailureReason":"why"}`
		secret := []byte("a private key in PKCS #8")

		made, err := client.CreateImportJob(ctx, job, gcp.KeyHSM)
		Expect(err).NotTo(HaveOccurred())
		_, err = client.ImportCryptoKeyVersion(ctx, gcp.KeyImport{Key: key, Job: made, Algorithm: gcp.KeyRS256, PKCS8: secret})
		Expect(err).To(MatchError(ContainSubstring("PENDING_GENERATION")))
		ready, err := client.GetImportJob(ctx, job)
		Expect(err).NotTo(HaveOccurred())
		Expect(client.ImportCryptoKeyVersion(ctx, gcp.KeyImport{Key: key, Job: ready, Algorithm: gcp.KeyRS256, PKCS8: secret})).
			To(Equal(&gcp.CryptoKeyVersion{Name: version, State: gcp.VersionPendingImport}))
		Expect(client.GetCryptoKeyVersion(ctx, version)).To(Equal(&gcp.CryptoKeyVersion{Name: version, State: gcp.VersionImportFailed, ImportFailureReason: "why"}))

		other := *ready
		other.ImportMethod = "RSA_OAEP_3072_SHA1_AES_256"
		_, err = client.ImportCryptoKeyVersion(ctx, gcp.KeyImport{Key: key, Job: &other, Algorithm: gcp.KeyRS256, PKCS8: secret})
		Expect(err).To(MatchError(ContainSubstring("SHA1")))

		requests := api.Requests()
		Expect(requests).To(HaveLen(4))
		Expect(requests[0].Query).To(HaveKeyWithValue("importJobId", []string{"first"}))
		Expect(jsonBody(requests[0])).To(Equal(map[string]any{"importMethod": "RSA_OAEP_3072_SHA256_AES_256", "protectionLevel": "HSM"}))
		sent := jsonBody(requests[2])
		Expect(sent).To(And(HaveKeyWithValue("importJob", job), HaveKeyWithValue("algorithm", gcp.KeyRS256)))
		Expect(string(requests[2].Body)).NotTo(ContainSubstring(base64.StdEncoding.EncodeToString(secret)))
		wrapped, err := base64.StdEncoding.DecodeString(sent["wrappedKey"].(string))
		Expect(err).NotTo(HaveOccurred())
		ephemeral, err := rsa.DecryptOAEP(sha256.New(), nil, wrapping, wrapped[:wrapping.Size()], nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(ephemeral).To(HaveLen(32))
		Expect(wrapped[wrapping.Size():]).To(HaveLen(len(secret) + 8))
	})

	It("lists the versions of a key, on every page", func(ctx SpecContext) {
		answers["GET /v1/"+key+"/cryptoKeyVersions"] = `{"cryptoKeyVersions":[{"name":"` + version + `","state":"ENABLED"}],"nextPageToken":"more"}`
		pages := 0
		paged := newFakeAPI(func(w http.ResponseWriter, r *http.Request, _ []byte) {
			if pages++; r.URL.Query().Get("pageToken") == "more" {
				writeJSON(w, 200, `{"cryptoKeyVersions":[{"name":"2"}]}`)
				return
			}
			writeJSON(w, 200, answers[r.Method+" "+r.URL.Path])
		})
		DeferCleanup(paged.Close)
		client, err := gcp.NewKMSClient(options(paged))
		Expect(err).NotTo(HaveOccurred())
		Expect(client.ListCryptoKeyVersions(ctx, key)).To(Equal([]gcp.CryptoKeyVersion{{Name: version, State: gcp.VersionEnabled}, {Name: "2"}}))
		Expect(pages).To(Equal(2))
	})

	It("asks nothing about a name that is not one", func(ctx SpecContext) {
		_, err := client.ListCryptoKeyVersions(ctx, ring)
		Expect(err).To(HaveOccurred())
		_, err = client.CreateImportJob(ctx, ring, gcp.KeyHSM)
		Expect(err).To(HaveOccurred())
		_, err = client.GetImportJob(ctx, key)
		Expect(err).To(HaveOccurred())
		_, err = client.GetCryptoKeyVersion(ctx, key)
		Expect(err).To(HaveOccurred())
		_, err = client.ImportCryptoKeyVersion(ctx, gcp.KeyImport{Key: ring, Job: &gcp.ImportJob{State: gcp.ImportJobActive}, Algorithm: gcp.KeyRS256, PKCS8: []byte("k")})
		Expect(err).To(HaveOccurred())
		Expect(api.Requests()).To(BeEmpty())
	})
})
