package types

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("host credential references", func() {
	DescribeTable("round-trip through a string", func(raw string, want EnvVarSource) {
		var scanned EnvVar
		Expect(scanned.Scan(raw)).To(Succeed())
		Expect(scanned.ValueFrom).To(HaveValue(Equal(want)))
		Expect(scanned.String()).To(Equal(raw))
		Expect(scanned.IsEmpty()).To(BeFalse())
		Expect(scanned.Value()).To(Equal(raw))
	},
		Entry("git host", "git-credential://github.com", EnvVarSource{GitCredential: new("git-credential://github.com")}),
		Entry("git path and username", "git-credential://ghe.example.com:8443/acme/api?username=ci", EnvVarSource{GitCredential: new("git-credential://ghe.example.com:8443/acme/api?username=ci")}),
		Entry("keychain", "keychain://gh:github.com/ci", EnvVarSource{Keychain: new("keychain://gh:github.com/ci")}),
	)

	DescribeTable("read what a reference names", func(parse func() (any, error), want any) {
		Expect(parse()).To(Equal(want))
	},
		Entry("git", func() (any, error) {
			return ParseGitCredentialReference("git-credential://github.com/acme/api?username=ci%20bot")
		}, GitCredentialReference{Host: "github.com", Path: "acme/api", Username: "ci bot"}),
		Entry("keychain", func() (any, error) { return ParseKeychainReference("keychain://https:%2F%2Fgithub.com/ci%20bot") },
			KeychainReference{Service: "https://github.com", Account: "ci bot"}),
	)

	DescribeTable("refuse what is malformed, without repeating it", func(raw string) {
		var scanned EnvVar
		err := scanned.Scan(raw)
		Expect(err).To(HaveOccurred())
		if _, rest, _ := strings.Cut(raw, "://"); rest != "" {
			Expect(err.Error()).NotTo(ContainSubstring(rest))
		}
	},
		Entry("git without a host", "git-credential://"),
		Entry("git with a password", "git-credential://user:example@github.com"),
		Entry("git with a fragment", "git-credential://github.com#example"),
		Entry("git with an unknown option", "git-credential://github.com?helper=evil"),
		Entry("git with a second username", "git-credential://github.com?username=a&username=b"),
		Entry("git path that adds a line to the request", "git-credential://github.com/a%0Ahost=evil.example.com"),
		Entry("git username that adds a line to the request", "git-credential://github.com?username=a%0Ahost=evil.example.com"),
		Entry("keychain without an account", "keychain://example"),
		Entry("keychain with an empty account", "keychain://example/"),
		Entry("keychain with three parts", "keychain://example/b/c"),
		Entry("keychain with a control character", "keychain://example/b%00"),
	)

	It("does not write a malformed reference of a resource back", func() {
		for scheme, source := range map[string]EnvVarSource{
			GitCredentialScheme: {GitCredential: new("example")},
			KeychainScheme:      {Keychain: new("example")},
		} {
			Expect(source.String()).To(Equal(scheme))
			_, err := EnvVar{ValueFrom: &source}.Value()
			Expect(err).To(HaveOccurred())
		}
	})
})
