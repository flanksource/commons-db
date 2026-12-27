package connection

import (
	"bytes"
	gocontext "context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/flanksource/commons/http/middlewares/awssigv4"
	"github.com/flanksource/commons/logger"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
	"github.com/flanksource/commons-db/context"
)

func TestTraceShowsNoKMSPlaintext(t *testing.T) {
	secret := base64.StdEncoding.EncodeToString([]byte("not-for-the-log"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"Plaintext":"`+secret+`"}`)
	}))
	defer server.Close()

	stdout, stderr, output := os.Stdout, os.Stderr, logger.GetOutput()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// The logger keeps the output it started with, and HTTP logging has its own.
	os.Stdout, os.Stderr = write, write
	logger.SetOutput(write)
	defer func() {
		os.Stdout, os.Stderr = stdout, stderr
		logger.SetOutput(output)
	}()

	log := logger.New("aws-trace-test")
	log.SetLogLevel(logger.Trace4)
	ctx := context.NewContext(gocontext.Background())
	ctx.Logger = log
	customize := traceHTTP(ctx)
	if customize == nil {
		t.Fatal("the context is not tracing")
	}
	session, err := cloudaws.NewSession(cloudaws.SessionOptions{
		Region: "eu-west-1", ServiceEndpoints: map[string]string{cloudaws.ServiceKMS: server.URL}, Customize: customize,
		Credentials: awssigv4.NewStaticCredentialsProvider(awssigv4.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = session.KMS().Decrypt(ctx, cloudaws.KMSDecryptInput{CiphertextBlob: []byte("sealed")})
	_ = write.Close()
	logged, readErr := io.ReadAll(read)
	if err != nil || readErr != nil {
		t.Fatal(err, readErr)
	}
	if !bytes.Contains(logged, []byte("TrentService.Decrypt")) {
		t.Fatalf("the request was not logged: %s", logged)
	}
	if bytes.Contains(logged, []byte(secret)) {
		t.Fatalf("the plaintext was logged: %s", logged)
	}
}
