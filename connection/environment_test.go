package connection

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/types"
	"github.com/flanksource/commons/http/middlewares/awssigv4"
	"github.com/samber/lo"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Connection environment setup", func() {
	for _, provider := range []string{"azure", "gcp"} {
		It("isolates "+provider+" CLI authentication and removes its cache", func() {
			dir := GinkgoT().TempDir()
			bin := filepath.Join(dir, "bin")
			Expect(os.MkdirAll(bin, 0700)).To(Succeed())
			tool, variable := "az", "AZURE_CONFIG_DIR"
			connections := ExecConnections{Azure: &AzureConnection{ClientID: &types.EnvVar{ValueStatic: "client"}, ClientSecret: &types.EnvVar{ValueStatic: "secret"}, TenantID: "tenant"}}
			if provider == "gcp" {
				tool, variable = "gcloud", "CLOUDSDK_CONFIG"
				connections = ExecConnections{GCP: &GCPConnection{Credentials: &types.EnvVar{ValueStatic: `{"type":"service_account"}`}}}
			}
			Expect(os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\ntest -n \"$"+variable+"\" || exit 9\nprintf '%s' \"$"+variable+"\" > \"$PROJECTION_CACHE_RECORD\"\n"), 0700)).To(Succeed())
			GinkgoT().Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			record := filepath.Join(dir, "cache-path")
			cmd := exec.Command("true")
			cmd.Dir, cmd.Env = dir, append(os.Environ(), "PROJECTION_CACHE_RECORD="+record)
			result, err := SetupConnection(dbcontext.New(), connections, cmd)
			Expect(err).NotTo(HaveOccurred())
			cache, err := os.ReadFile(record)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(cache)).To(BeADirectory())
			Expect(cmd.Env).To(ContainElement(variable + "=" + string(cache)))
			Expect(result.Cleanup()).To(Succeed())
			Expect(string(cache)).NotTo(BeAnExistingFile())
		})
	}
	Describe("an AWS connection named by profile alone", func() {
		BeforeEach(func() {
			for _, name := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_REGION", "AWS_DEFAULT_REGION"} {
				GinkgoT().Setenv(name, "")
			}
			DeferCleanup(RegisterAWSCredentialsHook, AWSCredentialsHook(nil))
		})

		It("writes the CLI the credentials and region the profile resolves to", func() {
			RegisterAWSCredentialsHook(func(_ context.Context, conn *AWSConnection) (AWSHookCredentials, error) {
				Expect(conn.Profile).To(Equal("example-profile"))
				return AWSHookCredentials{Region: "eu-west-1", Provider: awssigv4.NewStaticCredentialsProvider(awssigv4.Credentials{
					AccessKeyID: "hook-access", SecretAccessKey: "hook-secret", SessionToken: "hook-session"})}, nil
			})
			cmd := exec.Command("true")
			cmd.Dir = GinkgoT().TempDir()

			result, err := SetupConnection(dbcontext.New(), ExecConnections{AWS: &AWSConnection{Profile: "example-profile"}}, cmd)

			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(result.Cleanup)
			credentials, found := lo.Find(cmd.Env, func(env string) bool { return strings.HasPrefix(env, "AWS_SHARED_CREDENTIALS_FILE=") })
			Expect(found).To(BeTrue(), "%v", cmd.Env)
			written, err := os.ReadFile(strings.TrimPrefix(credentials, "AWS_SHARED_CREDENTIALS_FILE="))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(written)).To(Equal("[default]\naws_access_key_id = hook-access\naws_secret_access_key = hook-secret\naws_session_token=hook-session\n"))
			Expect(cmd.Env).To(ContainElement("AWS_DEFAULT_REGION=eu-west-1"))
		})

		It("fails when nothing can read the profile, writing no credentials", func() {
			cmd := exec.Command("true")
			cmd.Dir = GinkgoT().TempDir()

			_, err := SetupConnection(dbcontext.New(), ExecConnections{AWS: &AWSConnection{Profile: "example-profile"}}, cmd)

			Expect(err).To(MatchError(And(ContainSubstring(`profile "example-profile"`), ContainSubstring("awssdk.Install()"))))
			Expect(filepath.Join(cmd.Dir, ".creds")).NotTo(BeAnExistingFile())
		})
	})

	It("does not follow a link in the working directory out of it", func() {
		workDir, outside := GinkgoT().TempDir(), GinkgoT().TempDir()
		Expect(os.Symlink(outside, filepath.Join(workDir, ".creds"))).To(Succeed())
		aws := ExecConnections{AWS: &AWSConnection{AccessKey: types.EnvVar{ValueStatic: "linked-access-key"}, SecretKey: types.EnvVar{ValueStatic: "linked-secret-key"}}}

		_, err := SetupConnection(dbcontext.New(), aws, &exec.Cmd{Dir: workDir})

		Expect(err).To(MatchError(And(ContainSubstring("create credentials directory"), Not(ContainSubstring(workDir)))))
		Expect(os.ReadDir(outside)).To(BeEmpty())
	})

	It("removes credentials when a later connection setup fails", func() {
		workDir := GinkgoT().TempDir()
		GinkgoT().Setenv("PATH", "")
		cmd := exec.Command("true")
		cmd.Dir = workDir

		result, err := SetupConnection(dbcontext.NewContext(context.Background()), ExecConnections{
			AWS: &AWSConnection{
				AccessKey: types.EnvVar{ValueStatic: "cleanup-access-key"},
				SecretKey: types.EnvVar{ValueStatic: "cleanup-secret-key"},
			},
			Azure: &AzureConnection{
				ClientID:     &types.EnvVar{ValueStatic: "cleanup-client"},
				ClientSecret: &types.EnvVar{ValueStatic: "cleanup-client-secret"},
				TenantID:     "cleanup-tenant",
			},
		}, cmd)
		Expect(err).To(HaveOccurred())
		Expect(result).To(BeNil())

		credentialFiles, globErr := filepath.Glob(filepath.Join(workDir, ".creds", "cred-*", "credentials"))
		Expect(globErr).ToNot(HaveOccurred())
		Expect(credentialFiles).To(BeEmpty())
	})
})
