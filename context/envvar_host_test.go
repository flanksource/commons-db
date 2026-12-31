package context

import (
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/zalando/go-keyring"

	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

var _ = ginkgo.Describe("host credential references", func() {
	ginkgo.BeforeEach(func() {
		envCache.Flush()
		ginkgo.DeferCleanup(envCache.Flush)
	})

	ginkgo.Context("git credential helpers", func() {
		var dir string

		// helper makes script the user's only git credential helper, and returns the
		// file with what it was asked.
		helper := func(script string) string {
			asked, path, config := filepath.Join(dir, "asked"), filepath.Join(dir, "helper"), filepath.Join(dir, "gitconfig")
			body := "#!/bin/sh\n[ \"$1\" = get ] || exit 0\ncat >> '" + asked + "'\n" + script + "\n"
			Expect(os.WriteFile(path, []byte(body), 0o700)).To(Succeed()) //nolint:gosec
			Expect(os.WriteFile(config, []byte("[credential]\n\thelper = "+path+"\n"), 0o600)).To(Succeed())
			ginkgo.GinkgoT().Setenv("GIT_CONFIG_GLOBAL", config)
			return asked
		}

		ginkgo.BeforeEach(func() {
			dir = ginkgo.GinkgoT().TempDir()
			ginkgo.GinkgoT().Setenv("GIT_CONFIG_NOSYSTEM", "1")
		})

		ginkgo.It("gives a github connection the password of the host", func() {
			const reference = "git-credential://github.com?username=ci"
			asked := helper("echo username=ci\necho password=from-helper")
			hydrated, err := HydrateConnection(New(), &models.Connection{Name: "hub", Type: models.ConnectionTypeGithub, Password: reference})
			Expect(err).NotTo(HaveOccurred())
			Expect(hydrated.Password).To(Equal("from-helper"))
			request, err := os.ReadFile(asked)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(request)).To(And(ContainSubstring("protocol=https\n"), ContainSubstring("host=github.com\n"), ContainSubstring("username=ci\n")))

			Expect(GetEnvStringFromCache(New(), reference, "")).To(Equal("from-helper"))
			Expect(os.ReadFile(asked)).To(Equal(request), "a cached password asks the helper once")
		})

		ginkgo.It("fails without a prompt when no helper has a password", func() {
			helper("exit 0")
			prompted := filepath.Join(dir, "prompted")
			askpass := filepath.Join(dir, "askpass")
			Expect(os.WriteFile(askpass, []byte("#!/bin/sh\ntouch '"+prompted+"'\necho typed\n"), 0o700)).To(Succeed()) //nolint:gosec
			ginkgo.GinkgoT().Setenv("GIT_ASKPASS", askpass)
			ginkgo.GinkgoT().Setenv("SSH_ASKPASS", askpass)
			_, err := GetEnvStringFromCache(New(), "git-credential://github.com", "")
			Expect(err).To(MatchError(And(ContainSubstring("git-credential://github.com"), ContainSubstring("terminal prompts disabled"))))
			Expect(prompted).NotTo(BeAnExistingFile())
		})

		ginkgo.It("ignores the helpers of the repository it runs in", func() {
			helper("echo username=ci\necho password=from-user")
			repository := filepath.Join(dir, "repository")
			git := filepath.Join(repository, ".git")
			Expect(os.MkdirAll(filepath.Join(git, "objects"), 0o700)).To(Succeed())
			Expect(os.MkdirAll(filepath.Join(git, "refs"), 0o700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(git, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600)).To(Succeed())
			config := "[credential]\n\thelper =\n\thelper = \"!f() { echo username=ci; echo password=from-repository; }; f\"\n"
			Expect(os.WriteFile(filepath.Join(git, "config"), []byte(config), 0o600)).To(Succeed())
			ginkgo.GinkgoT().Chdir(repository)
			ginkgo.GinkgoT().Setenv("GIT_DIR", git)
			Expect(GetEnvStringFromCache(New(), "git-credential://github.com", "")).To(Equal("from-user"))
		})
	})

	ginkgo.DescribeTable("reads git's answer", func(answer, password, failure string) {
		got, _, err := parseGitCredential(answer)
		if failure != "" {
			Expect(err).To(MatchError(ContainSubstring(failure)))
			return
		}
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(password))
	},
		ginkgo.Entry("a password with =", "protocol=https\npassword=a=b=\n", "a=b=", ""),
		ginkgo.Entry("no password", "username=ci\n", "", "no password"),
		ginkgo.Entry("one about to expire", "password=a\npassword_expiry_utc="+strconv.FormatInt(time.Now().Add(30*time.Second).Unix(), 10)+"\n", "", "expires too soon"),
		ginkgo.Entry("an expiry that is no number", "password=a\npassword_expiry_utc=soon\n", "", "not a number"),
	)

	ginkgo.Context("keychain", func() {
		ginkgo.BeforeEach(func() {
			previous := readKeychainFunc
			ginkgo.DeferCleanup(func() { readKeychainFunc = previous })
			readKeychainFunc = func(wanted types.KeychainReference) (string, error) {
				if wanted == (types.KeychainReference{Service: "gh:github.com", Account: "ci"}) {
					return "from-keychain", nil
				}
				return "", keyring.ErrNotFound
			}
		})

		ginkgo.It("gives a github connection the item", func() {
			hydrated, err := HydrateConnection(New(), &models.Connection{Name: "hub", Type: models.ConnectionTypeGithub, Password: "keychain://gh:github.com/ci"})
			Expect(err).NotTo(HaveOccurred())
			Expect(hydrated.Password).To(Equal("from-keychain"))
		})

		ginkgo.It("fails when there is no such item", func() {
			_, err := GetEnvStringFromCache(New(), "keychain://gh:github.com/other", "")
			Expect(err).To(MatchError(keyring.ErrNotFound))
		})
	})
})
