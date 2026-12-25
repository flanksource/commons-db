//go:build !wasm && onepassword_sideload

package context

import (
	gocontext "context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// onePasswordSDK is where the version of 1Password's Go SDK that go.mod
// requires is on this machine.
var onePasswordSDK = sync.OnceValue(func() string {
	const module = "github.com/1password/onepassword-sdk-go"
	output, err := exec.Command("go", "mod", "download", module).CombinedOutput()
	Expect(err).NotTo(HaveOccurred(), string(output))
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", module).Output()
	Expect(err).NotTo(HaveOccurred())
	return strings.TrimSpace(string(dir))
})

func useOnePasswordCore() {
	ginkgo.GinkgoT().Setenv(OnePasswordCoreEnv, filepath.Join(onePasswordSDK(), "internal", "wasm", "core.wasm"))
}

var _ = ginkgo.Describe("1Password core file", func() {
	ginkgo.It("is the one of the SDK version in go.mod", func() {
		wasm, err := readOnePasswordCore(filepath.Join(onePasswordSDK(), "internal", "wasm", "core.wasm"))
		Expect(err).NotTo(HaveOccurred())
		Expect(wasm).To(HaveLen(onePasswordCoreSize))
		Expect(os.ReadFile(filepath.Join(onePasswordSDK(), "internal", "release", "version-build"))).To(BeEquivalentTo(onePasswordCoreVersion))
	})

	ginkgo.It("runs no other", func() {
		wasm, err := os.ReadFile(filepath.Join(onePasswordSDK(), "internal", "wasm", "core.wasm"))
		Expect(err).NotTo(HaveOccurred())
		wasm[len(wasm)-1] ^= 1
		altered := filepath.Join(ginkgo.GinkgoT().TempDir(), "core.wasm")
		Expect(os.WriteFile(altered, wasm, 0o600)).To(Succeed())
		_, err = readOnePasswordCore(altered)
		Expect(err).To(MatchError(ContainSubstring("is not the 1password core this build was made for")))
	})

	ginkgo.It("says which setting is missing", func() {
		_, err := readOnePasswordCore("")
		Expect(err).To(MatchError(ContainSubstring("set COMMONS_DB_ONEPASSWORD_CORE")))
	})

	ginkgo.It("answers in the form this package reads, and sends to 1Password alone", ginkgo.Serial, func() {
		useOnePasswordCore()
		signIn, err := loadOnePasswordCore()
		Expect(err).NotTo(HaveOccurred())
		_, err = signIn(gocontext.Background(), serviceAccountToken("1password.example.com"))
		Expect(err).To(MatchError(And(ContainSubstring("1password.example.com"), ContainSubstring("not allowed"))))
	})
})
