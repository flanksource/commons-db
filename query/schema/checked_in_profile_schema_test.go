package schema_test

import (
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/query/schema"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// The query UI bundles schemas/profile.json rather than fetching the served
// schema, so a stale file ships a profile editor that disagrees with the server
// (an OpenTelemetry profile offered no OpenSearch connections).
var _ = Describe("Checked-in profile schema", func() {
	It("matches the generator, so the editor offers what the server accepts", func() {
		for file, generated := range map[string]schema.Schema{
			"profile.json":     schema.Profile(),
			"src/profile.json": schema.ProfileSource(),
		} {
			body, err := os.ReadFile(filepath.Join("..", "..", "schemas", file))
			Expect(err).NotTo(HaveOccurred())
			expected, err := schema.JSON(generated)
			Expect(err).NotTo(HaveOccurred())
			Expect(body).To(MatchJSON(expected), file+" is stale: run go run ./hack/gen-schemas")
		}
	})
})
