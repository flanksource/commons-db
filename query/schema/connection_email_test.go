package schema_test

import (
	"github.com/flanksource/commons-db/mail"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query/schema"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Email connection form", func() {
	It("exposes the SMTP server, credentials and delivery properties consumed by the mail sender", func() {
		component := branchFor(schema.Connection(schema.ConnectionOptions{}), models.ConnectionTypeEmail)
		Expect(component["required"]).To(ContainElements("url", "properties"))
		fields := component["properties"].(schema.Schema)
		Expect(fields["username"]).To(HaveKeyWithValue("x-clicky-component", "k8s-secret-selector"))
		Expect(fields["password"]).To(HaveKeyWithValue("format", "password"))
		settings := fields["properties"].(schema.Schema)
		Expect(settings["required"]).To(ContainElement("fromAddress"))
		props := settings["properties"].(schema.Schema)
		Expect(props["auth"]).To(HaveKeyWithValue("enum", []string{"None", "Plain", "OAuth2"}))
		Expect(props["encryption"]).To(HaveKeyWithValue("enum", []string{"Auto", "ExplicitTLS", "ImplicitTLS", "None"}))
		values := map[string]string{"fromAddress": "alerts@example.org", "fromName": "Alerts", "auth": "Plain", "encryption": "ImplicitTLS", "to": "ops@example.org"}
		for key := range values {
			Expect(props).To(HaveKey(key))
		}
		server, err := mail.FromConnection(&models.Connection{Type: models.ConnectionTypeEmail, URL: "smtp://mail.example.org:465", Properties: values})
		Expect(err).NotTo(HaveOccurred())
		Expect(server).To(Equal(mail.SMTPConnection{
			Host: "mail.example.org", Port: 465, FromAddress: "alerts@example.org", FromName: "Alerts",
			Auth: mail.AuthPlain, Encryption: mail.EncryptionImplicitTLS, To: []string{"ops@example.org"},
		}))
	})
})
