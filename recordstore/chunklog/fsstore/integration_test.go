package fsstore_test

import (
	"cmp"
	"fmt"
	"os"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons/http/middlewares/awssigv4"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
	"github.com/flanksource/commons-db/cloud/gcp"
	"github.com/flanksource/commons-db/fs"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/fsstore"
)

// The servers are the ones CI starts in .github/workflows/test.yml (s3mock and
// fake-gcs-server), named by the same variables the fs and connection tests use.

func testBucket(variable string) string {
	return cmp.Or(os.Getenv(variable), "commons-db-test")
}

func specRoot() string { return fmt.Sprintf("chunklog-fsstore/%d/", time.Now().UnixNano()) }

var _ = Describe("a store over an S3 bucket", Label("integration"), func() {
	storeBehaviour(func() (chunklog.Store, string) {
		endpoint := os.Getenv("COMMONS_DB_S3_TEST_ENDPOINT")
		if endpoint == "" {
			Skip("set COMMONS_DB_S3_TEST_ENDPOINT to an S3-compatible server to run S3 specs")
		}
		session, err := cloudaws.NewSession(cloudaws.SessionOptions{
			Region: "us-east-1", Endpoint: endpoint,
			Credentials: awssigv4.NewStaticCredentialsProvider(awssigv4.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}),
		})
		Expect(err).NotTo(HaveOccurred())
		store := fsstore.NewS3(fs.S3FSOptions{Bucket: testBucket("COMMONS_DB_S3_TEST_BUCKET"), Session: session, S3: cloudaws.S3Options{PathStyle: true}})
		return store, specRoot()
	}, sequentialFencing)
})

var _ = Describe("a store over a GCS bucket", Label("integration"), func() {
	storeBehaviour(func() (chunklog.Store, string) {
		endpoint := os.Getenv("COMMONS_DB_GCS_TEST_ENDPOINT")
		if endpoint == "" {
			Skip("set COMMONS_DB_GCS_TEST_ENDPOINT to a GCS-compatible server (e.g. http://127.0.0.1:4443/storage/v1/) to run GCS specs")
		}
		client, err := gcp.NewStorageClient(gcp.Options{Endpoint: endpoint})
		Expect(err).NotTo(HaveOccurred())
		return fsstore.NewGCS(GinkgoT().Context(), testBucket("COMMONS_DB_GCS_TEST_BUCKET"), client), specRoot()
	}, untestedFencing)
})
