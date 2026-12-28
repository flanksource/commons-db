package types

import (
	"encoding/json"
	"os"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestOIDCSource(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "OIDC source")
}

// oidcReferences are shared with the form in clicky-ui, which writes the same strings.
func oidcReferences() (valid, invalid map[string]string) {
	data, err := os.ReadFile("testdata/oidc_references.json")
	if err != nil {
		panic(err)
	}
	var out struct{ Valid, Invalid map[string]string }
	if err := json.Unmarshal(data, &out); err != nil {
		panic(err)
	}
	return out.Valid, out.Invalid
}

var _ = Describe("an oidc reference", func() {
	valid, invalid := oidcReferences()
	for name, raw := range valid {
		It("reads back "+name, func() {
			var scanned, decoded EnvVar
			Expect(scanned.Scan(raw)).To(Succeed())
			Expect(scanned.ValueFrom.OIDC).NotTo(BeNil())
			Expect(scanned.String()).To(Equal(raw))
			Expect(scanned.IsEmpty()).To(BeFalse())
			Expect(scanned.Value()).To(Equal(raw))
			data, err := json.Marshal(scanned)
			Expect(err).NotTo(HaveOccurred())
			Expect(json.Unmarshal(data, &decoded)).To(Succeed())
			Expect(decoded).To(Equal(scanned))
			Expect(*scanned.DeepCopy()).To(Equal(scanned))
		})
	}
	for name, raw := range invalid {
		It("refuses "+name, func() {
			var scanned EnvVar
			err := scanned.Scan(raw)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).NotTo(ContainSubstring("hunter2"))
			Expect(scanned).To(Equal(EnvVar{}))
		})
	}

	It("has every field of its typed form", func() {
		var scanned EnvVar
		Expect(scanned.Scan(valid["token file to a token URL, with a client"])).To(Succeed())
		Expect(*scanned.ValueFrom.OIDC).To(Equal(OIDCSource{
			Identity: OIDCIdentity{ServiceAccount: &OIDCServiceAccount{TokenFile: "/var/run/secrets/tokens/sts"}},
			Exchange: &OIDCExchange{TokenURL: "https://sts.acme.dev/token", ClientID: "orders",
				ClientSecretRef: &SecretKeySelector{LocalObjectReference: LocalObjectReference{Name: "sts"}, Key: "key"}},
		}))
	})

	It("says which identities and targets there are too many of", func() {
		source := OIDCSource{Identity: OIDCIdentity{GCP: &OIDCGCPIdentity{}, Azure: &OIDCAzureIdentity{}}, GCP: &OIDCGCPTarget{}}
		Expect(source.Validate()).To(MatchError(ContainSubstring("exactly one identity of azure, ec2-instance, eks-pod-identity, gcp, serviceaccount, spiffe, got 2 [azure, gcp]")))
		source = OIDCSource{Identity: OIDCIdentity{GCP: &OIDCGCPIdentity{}}}
		Expect(source.Validate()).To(MatchError(ContainSubstring("exactly one target of azure, exchange, gcp, got 0 []")))
	})

	It("is not stored when it is invalid, nor taken for empty", func() {
		value := EnvVar{ValueFrom: &EnvVarSource{OIDC: &OIDCSource{}}}
		Expect(value.IsEmpty()).To(BeFalse())
		_, err := value.Value()
		Expect(err).To(HaveOccurred())
	})
})
