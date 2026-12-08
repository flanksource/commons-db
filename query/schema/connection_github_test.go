package schema_test

import (
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query/schema"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("GitHub connection authentication", func() {
	It("offers an optional API endpoint and distinct credential fields for each method", func() {
		component := schema.ConnectionComponents()[models.ConnectionTypeGithub]
		fields := component["properties"].(schema.Schema)
		Expect(fields).To(HaveKey("url"))
		Expect(component["required"]).NotTo(ContainElement("url"))
		branches := component["allOf"].([]any)
		Expect(branches).To(HaveLen(1))
		branch := branches[0].(schema.Schema)
		Expect(branch["else"].(schema.Schema)["properties"]).To(HaveKey("password"))
		Expect(branch["then"].(schema.Schema)["properties"]).To(HaveKey("certificate"))
	})

	It("validates the credentials for the selected authentication method", func() {
		connection := models.Connection{Name: "rules", Type: models.ConnectionTypeGithub, Password: "secret://rules/token"}
		Expect(schema.ValidateConnection(connection)).To(Succeed())

		connection.Password = ""
		connection.Properties = map[string]string{"authType": "github-app", "appID": "123", "installationID": "42"}
		Expect(schema.ValidateConnection(connection)).To(MatchError(ContainSubstring("certificate")))
		connection.Certificate = "secret://rules/private-key.pem"
		Expect(schema.ValidateConnection(connection)).To(Succeed())

		delete(connection.Properties, "installationID")
		Expect(schema.ValidateConnection(connection)).To(MatchError(ContainSubstring("installationID")))
	})
})
