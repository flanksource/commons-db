package awssdk_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"

	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/flanksource/commons/logger"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/connection/awssdk"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/types"
)

var _ = Describe("AWS SDK trace logging", func() {
	const (
		fakeSessionToken = "FAKE-SESSION-TOKEN-0123456789-NOT-A-REAL-CREDENTIAL"
		fakeSecretKey    = "FAKE-SECRET-KEY-0123456789-NOT-A-REAL-CREDENTIAL"
	)

	It("logs requests and bodies without the credentials they carry", func(ctx SpecContext) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/xml")
			_, _ = io.WriteString(w, `<AssumeRoleResponse><AssumeRoleResult><Credentials><AccessKeyId>FAKEKEYID</AccessKeyId><SecretAccessKey>`+
				fakeSecretKey+`</SecretAccessKey><SessionToken>`+fakeSessionToken+
				`</SessionToken><Expiration>2030-01-01T00:00:00Z</Expiration></Credentials></AssumeRoleResult></AssumeRoleResponse>`)
		}))
		DeferCleanup(server.Close)

		traced := context.New()
		log := logger.GetLogger("awssdk-redaction")
		log.SetLogLevel(logger.LogLevel(9))
		traced.Logger = log

		output := captureOutput(func() {
			cfg, err := awssdk.Config(traced.WithTrace(), &connection.AWSConnection{
				Region:       "us-east-1",
				AccessKey:    types.EnvVar{ValueStatic: "FAKEKEYID"},
				SecretKey:    types.EnvVar{ValueStatic: fakeSecretKey},
				SessionToken: types.EnvVar{ValueStatic: fakeSessionToken},
			})
			Expect(err).ToNot(HaveOccurred())
			role, session := "arn:aws:iam::000000000000:role/example", "example"
			result, err := sts.NewFromConfig(cfg, func(o *sts.Options) { o.BaseEndpoint = &server.URL }).
				AssumeRole(ctx, &sts.AssumeRoleInput{RoleArn: &role, RoleSessionName: &session})
			Expect(err).ToNot(HaveOccurred())
			Expect(*result.Credentials.SessionToken).To(Equal(fakeSessionToken))
		})

		Expect(output).To(And(ContainSubstring("Amz-Sdk-Request"), ContainSubstring("Action=AssumeRole"), ContainSubstring("AssumeRoleResult")), "HTTP logging must stay on")
		Expect(output).ToNot(ContainSubstring(fakeSessionToken))
		Expect(output).ToNot(ContainSubstring(fakeSecretKey))
	})
})

// captureOutput returns what fn writes to stdout and stderr, where HTTP dumps go
// regardless of the logger's own output.
func captureOutput(fn func()) string {
	reader, writer, err := os.Pipe()
	Expect(err).ToNot(HaveOccurred())
	output := make(chan string)
	go func() {
		data, _ := io.ReadAll(reader)
		output <- string(data)
	}()

	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = writer, writer
	func() {
		defer func() {
			os.Stdout, os.Stderr = stdout, stderr
			_ = writer.Close()
		}()
		fn()
	}()
	return <-output
}
