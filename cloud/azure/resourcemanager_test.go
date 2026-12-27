package azure_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/cloud/azure"
)

var _ = Describe("ResourceManagerClient", func() {
	const group = "/subscriptions/s/resourceGroups/telltale"
	type request struct {
		Line, Version string
		Body          any
	}
	var (
		aad     *fakeAAD
		client  *azure.ResourceManagerClient
		asked   []request
		answers map[string]string
		status  int
	)

	BeforeEach(func() {
		aad, asked, answers, status = newFakeAAD(), nil, map[string]string{}, http.StatusOK
		DeferCleanup(aad.Close)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			got := request{Line: r.Method + " " + r.URL.Path, Version: r.URL.Query().Get("api-version")}
			raw, err := io.ReadAll(r.Body)
			Expect(err).NotTo(HaveOccurred())
			if len(raw) > 0 {
				Expect(json.Unmarshal(raw, &got.Body)).To(Succeed())
			}
			asked = append(asked, got)
			w.WriteHeader(status)
			if answer, ok := answers[got.Line]; ok {
				_, _ = w.Write([]byte(answer))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		}))
		DeferCleanup(server.Close)
		var err error
		client, err = azure.NewResourceManagerClient(azure.ResourceManagerOptions{SubscriptionID: "s", Credential: aad.Credential(), Endpoint: server.URL + "/"})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			for _, scope := range aad.Scopes() {
				Expect(scope).To(Equal(server.URL + "/.default"))
			}
		})
	})

	It("registers a resource provider and says how far it is", func() {
		answers["POST /subscriptions/s/providers/Microsoft.ManagedIdentity/register"] = `{"registrationState":"Registering"}`
		answers["GET /subscriptions/s/providers/Microsoft.ManagedIdentity"] = `{"registrationState":"Registered"}`
		Expect(client.RegisterProvider(ctx(), "Microsoft.ManagedIdentity")).To(Equal("Registering"))
		Expect(client.ProviderState(ctx(), "Microsoft.ManagedIdentity")).To(Equal("Registered"))
	})

	It("creates a group and an identity that trusts an OIDC issuer", func() {
		answers["PUT "+group] = `{"id":"` + group + `","name":"telltale","location":"westeurope"}`
		identity := group + "/providers/Microsoft.ManagedIdentity/userAssignedIdentities/broker"
		answers["PUT "+identity] = `{"id":"` + identity + `","properties":{"principalId":"p","clientId":"c","tenantId":"t"}}`
		ref := azure.IdentityRef{ResourceGroup: "telltale", Name: "broker"}

		Expect(client.PutResourceGroup(ctx(), azure.ResourceGroup{Name: "telltale", Location: "westeurope"})).
			To(Equal(&azure.ResourceGroup{ID: group, Name: "telltale", Location: "westeurope"}))
		made, err := client.PutManagedIdentity(ctx(), ref, "westeurope")
		Expect(err).NotTo(HaveOccurred())
		Expect(made.Properties.PrincipalID).To(Equal("p"))
		Expect(client.PutFederatedCredential(ctx(), ref, azure.FederatedCredential{Name: "telltale", Issuer: "https://broker.example.com", Subject: "role:admin", Audiences: []string{"api://AzureADTokenExchange"}})).To(Succeed())

		Expect(asked).To(Equal([]request{
			{Line: "PUT " + group, Version: "2021-04-01", Body: map[string]any{"location": "westeurope"}},
			{Line: "PUT " + identity, Version: "2024-11-30", Body: map[string]any{"location": "westeurope"}},
			{Line: "PUT " + identity + "/federatedIdentityCredentials/telltale", Version: "2024-11-30", Body: map[string]any{"properties": map[string]any{
				"issuer": "https://broker.example.com", "subject": "role:admin", "audiences": []any{"api://AzureADTokenExchange"}}}},
		}))
	})

	It("gives a role under a name that depends on nothing else", func() {
		reader := azure.RoleAssignment{Scope: group, RoleDefinitionID: "acdd72a7-3385-48ef-bd42-f606fba81ae7", PrincipalID: "p"}
		other := reader
		other.PrincipalID = "q"
		for _, assignment := range []azure.RoleAssignment{reader, reader, other} {
			Expect(client.AssignRole(ctx(), assignment)).To(Succeed())
		}
		Expect(asked[0].Line).To(MatchRegexp(`^PUT ` + group + `/providers/Microsoft\.Authorization/roleAssignments/[0-9a-f]{8}-[0-9a-f]{4}-8[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`))
		Expect(asked[1]).To(Equal(asked[0]))
		Expect(asked[2].Line).NotTo(Equal(asked[0].Line))
		Expect(asked[0].Body).To(Equal(map[string]any{"properties": map[string]any{"principalId": "p", "principalType": "ServicePrincipal",
			"roleDefinitionId": "/subscriptions/s/providers/Microsoft.Authorization/roleDefinitions/acdd72a7-3385-48ef-bd42-f606fba81ae7"}}))
	})

	It("gives a role on a resource group whose name is not ASCII", func() {
		Expect(client.AssignRole(ctx(), azure.RoleAssignment{Scope: "/subscriptions/s/resourceGroups/équipe", RoleDefinitionID: "acdd72a7-3385-48ef-bd42-f606fba81ae7", PrincipalID: "p"})).To(Succeed())
		Expect(asked[0].Line).To(HavePrefix("PUT /subscriptions/s/resourceGroups/équipe/providers/"))
	})

	It("gives a role on the root container of a storage account", func() {
		scope := group + "/providers/Microsoft.Storage/storageAccounts/logs/blobServices/default/containers/$root"
		Expect(client.AssignRole(ctx(), azure.RoleAssignment{Scope: scope, RoleDefinitionID: "acdd72a7-3385-48ef-bd42-f606fba81ae7", PrincipalID: "p"})).To(Succeed())
		Expect(asked[0].Line).To(HavePrefix("PUT " + scope + "/providers/"))
	})

	DescribeTable("takes a role that is there for given, and no other refusal", func(code string, ok bool) {
		assignment := azure.RoleAssignment{Scope: group, RoleDefinitionID: "acdd72a7-3385-48ef-bd42-f606fba81ae7", PrincipalID: "p"}
		Expect(client.AssignRole(ctx(), assignment)).To(Succeed())
		status, answers[asked[0].Line] = http.StatusConflict, `{"error":{"code":"`+code+`","message":"m"}}`
		err := client.AssignRole(ctx(), assignment)
		Expect(err == nil).To(Equal(ok), "%v", err)
	},
		Entry("there", "RoleAssignmentExists", true),
		Entry("another conflict", "Conflict", false),
	)

	It("knows what is missing", func() {
		status, answers["GET "+group] = http.StatusNotFound, `{"error":{"code":"ResourceGroupNotFound","message":"m"}}`
		_, err := client.GetResourceGroup(ctx(), "telltale")
		Expect(azure.IsNotFound(err)).To(BeTrue())
	})

	It("asks nothing that is incomplete", func() {
		_, err := client.PutResourceGroup(ctx(), azure.ResourceGroup{Name: "telltale"})
		Expect(err).To(HaveOccurred())
		_, err = client.PutManagedIdentity(ctx(), azure.IdentityRef{Name: "broker"}, "westeurope")
		Expect(err).To(HaveOccurred())
		Expect(client.PutFederatedCredential(ctx(), azure.IdentityRef{ResourceGroup: "g", Name: "broker"}, azure.FederatedCredential{Name: "x"})).NotTo(Succeed())
		const reader = "acdd72a7-3385-48ef-bd42-f606fba81ae7"
		for _, scope := range []string{"", "/", "/subscriptions/other", "/subscriptions/s-2", group + "?x=", group + "#x", group + "/../other", group + "%2F.."} {
			Expect(client.AssignRole(ctx(), azure.RoleAssignment{Scope: scope, RoleDefinitionID: reader, PrincipalID: "p"})).NotTo(Succeed(), scope)
		}
		Expect(client.AssignRole(ctx(), azure.RoleAssignment{Scope: group, RoleDefinitionID: "Reader", PrincipalID: "p"})).NotTo(Succeed())
		Expect(asked).To(BeEmpty())
		_, err = azure.NewResourceManagerClient(azure.ResourceManagerOptions{Credential: aad.Credential()})
		Expect(err).To(HaveOccurred())
		_, err = azure.NewResourceManagerClient(azure.ResourceManagerOptions{SubscriptionID: "s", Credential: aad.Credential(), Endpoint: "http://management.example.com"})
		Expect(err).To(MatchError(ContainSubstring("https")))
		_, err = azure.NewLogAnalyticsClient(azure.LogAnalyticsOptions{Credential: aad.Credential(), Endpoint: "http://logs.example.com"})
		Expect(err).To(MatchError(ContainSubstring("https")))
		_, err = azure.NewKeyVaultClient(azure.KeyVaultOptions{Credential: aad.Credential(), VaultURL: "https://v.vault.azure.net?sig=secret"})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring("secret"))
	})
})
