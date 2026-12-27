package azure_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/oauth2"

	"github.com/flanksource/commons-db/cloud/azure"
)

type fixedToken string

func (t fixedToken) Token(context.Context, string) (*oauth2.Token, error) {
	return &oauth2.Token{AccessToken: string(t)}, nil
}

func jwt(claims string) fixedToken {
	return fixedToken("e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".c2ln")
}

var _ = Describe("Metadata", func() {
	var (
		metadata *azure.Metadata
		asked    []string
	)
	BeforeEach(func() {
		asked = nil
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			Expect(r.Header.Get("Metadata")).To(Equal("true"))
			Expect(r.URL.Query().Get("api-version")).To(Equal("2021-02-01"))
			asked = append(asked, r.URL.Path)
			switch r.URL.Path {
			case "/metadata/instance/compute":
				_, _ = io.WriteString(w, `{"resourceId":"/subscriptions/s/x","vmId":"v","name":"broker","subscriptionId":"s","resourceGroupName":"g","location":"westeurope","zone":"1","customData":"secret"}`)
			case "/metadata/instance/network":
				_, _ = io.WriteString(w, `{"interface":[{"ipv4":{"ipAddress":[{"privateIpAddress":"10.0.0.4","publicIpAddress":""}],"subnet":[{"address":"10.0.0.0","prefix":"24"}]},"ipv6":{"ipAddress":[{"privateIpAddress":"fd00::4"}]},"macAddress":"0011AAFFBB22"}]}`)
			default:
				_, _ = io.WriteString(w, `{"encoding":"pkcs7","signature":"MII`+r.URL.Query().Get("nonce")+`"}`)
			}
		}))
		DeferCleanup(server.Close)
		var err error
		metadata, err = azure.NewMetadata(server.URL)
		Expect(err).NotTo(HaveOccurred())
	})

	It("says what and where the machine is", func(ctx SpecContext) {
		Expect(metadata.Instance(ctx)).To(Equal(&azure.Instance{ID: "/subscriptions/s/x", VMID: "v", Name: "broker", SubscriptionID: "s", ResourceGroup: "g", Location: "westeurope", Zone: "1",
			Interfaces: []azure.NetworkInterface{{MAC: "0011AAFFBB22", PrivateIPs: []string{"10.0.0.4", "fd00::4"}, Subnets: []string{"10.0.0.0/24"}}}}))
		Expect(asked).To(Equal([]string{"/metadata/instance/compute", "/metadata/instance/network"}))
	})

	It("proves it for a nonce of ten digits", func(ctx SpecContext) {
		Expect(metadata.InstanceProof(ctx, "1234567890")).To(Equal("MII1234567890"))
		_, err := metadata.InstanceProof(ctx, "12")
		Expect(err).To(HaveOccurred())
		Expect(asked).To(Equal([]string{"/metadata/attested/document"}))
	})
})

var _ = Describe("WorkloadIdentity", func() {
	It("signs in with a token of an issuer, and says when that ends", func(ctx SpecContext) {
		var form url.Values
		status, answer := http.StatusOK, `{"access_token":"a","token_type":"Bearer","expires_in":3600}`
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			Expect(r.URL.Path).To(Equal("/tenant/oauth2/v2.0/token"))
			Expect(r.ParseForm()).To(Succeed())
			form = r.PostForm
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer)
		}))
		DeferCleanup(server.Close)
		var failure error
		identity := azure.WorkloadIdentity{TenantID: "tenant", ClientID: "client", Authority: server.URL + "/", Assertion: func(context.Context) (string, error) { return "the.jwt", failure }}
		token, err := identity.Token(ctx, "https://vault.azure.net/.default")
		Expect(err).NotTo(HaveOccurred())
		Expect(token.AccessToken).To(Equal("a"))
		Expect(token.Expiry).To(BeTemporally("~", time.Now().Add(time.Hour), time.Minute))
		Expect(form).To(Equal(url.Values{"grant_type": {"client_credentials"}, "client_id": {"client"}, "scope": {"https://vault.azure.net/.default"},
			"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"}, "client_assertion": {"the.jwt"}}))

		status, answer = http.StatusUnauthorized, `{"error":"invalid_client","error_description":"AADSTS700213: no matching federated identity"}`
		_, err = identity.Token(ctx, "s")
		Expect(err).To(Equal(&azure.APIError{StatusCode: 401, Code: "invalid_client", Message: "AADSTS700213: no matching federated identity"}))
		status, answer = http.StatusOK, `{}`
		_, err = identity.Token(ctx, "s")
		Expect(err).To(MatchError(ContainSubstring("no access token")))
		elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { Fail("sent the assertion on") }))
		DeferCleanup(elsewhere.Close)
		redirecting := httptest.NewServer(http.RedirectHandler(elsewhere.URL, http.StatusTemporaryRedirect))
		DeferCleanup(redirecting.Close)
		moved := identity
		moved.Authority = redirecting.URL
		_, err = moved.Token(ctx, "s")
		Expect(err).To(MatchError(ContainSubstring("307")))
		failure = errors.New("no broker")
		_, err = identity.Token(ctx, "s")
		Expect(err).To(MatchError(failure))
		identity.Authority = "http://login.example.com"
		_, err = identity.Token(ctx, "s")
		Expect(err).To(MatchError(ContainSubstring("https")))
	})
})

var _ = Describe("GetCaller", func() {
	DescribeTable("reads who it signs in as", func(ctx SpecContext, claims string, want azure.Caller) {
		Expect(azure.GetCaller(ctx, jwt(claims), "s")).To(Equal(&want))
	},
		Entry("a person", `{"tid":"t","oid":"o","appid":"cli","upn":"ada@example.com"}`, azure.Caller{TenantID: "t", ObjectID: "o", ClientID: "cli", Username: "ada@example.com"}),
		Entry("a person, version 2", `{"tid":"t","oid":"o","azp":"cli","preferred_username":"ada@example.com","idtyp":"user"}`, azure.Caller{TenantID: "t", ObjectID: "o", ClientID: "cli", Username: "ada@example.com"}),
		Entry("a person whom only the scopes give away", `{"tid":"t","oid":"o","azp":"cli","scp":"user_impersonation"}`, azure.Caller{TenantID: "t", ObjectID: "o", ClientID: "cli"}),
		Entry("a managed identity of version 1", `{"tid":"t","oid":"o","sub":"o","appid":"mi"}`, azure.Caller{TenantID: "t", ObjectID: "o", ClientID: "mi", Application: true}),
		Entry("a managed identity", `{"tid":"t","oid":"o","appid":"mi","idtyp":"app"}`, azure.Caller{TenantID: "t", ObjectID: "o", ClientID: "mi", Application: true}),
	)

	DescribeTable("says so when it cannot tell", func(ctx SpecContext, token fixedToken) {
		_, err := azure.GetCaller(ctx, token, "s")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring("opaque"))
	},
		Entry("opaque", fixedToken("opaque")), Entry("not base64", fixedToken("a.!opaque.c")), Entry("nobody", jwt(`{"tid":"t"}`)),
		Entry("a person or an application", jwt(`{"tid":"t","oid":"o","sub":"other","azp":"cli"}`)),
	)
})

var _ = Describe("Networks and vaults", func() {
	const (
		group   = "/subscriptions/s/resourceGroups/g/providers/"
		network = group + "Microsoft.Network/virtualNetworks/main"
	)
	var (
		client  *azure.ResourceManagerClient
		asked   []string
		bodies  []map[string]any
		answers map[string]string
	)
	BeforeEach(func() {
		asked, bodies, answers = nil, nil, map[string]string{}
		aad := newFakeAAD()
		DeferCleanup(aad.Close)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			line := r.Method + " " + r.URL.Path
			asked = append(asked, line)
			if r.Method == http.MethodPut {
				var body map[string]any
				Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
				bodies = append(bodies, body)
			}
			if answer, ok := answers[line]; ok {
				_, _ = io.WriteString(w, answer)
				return
			}
			if r.Method == http.MethodGet {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = io.WriteString(w, `{"id":"`+r.URL.Path+`","properties":{"provisioningState":"Succeeded"}}`)
		}))
		DeferCleanup(server.Close)
		var err error
		client, err = azure.NewResourceManagerClient(azure.ResourceManagerOptions{SubscriptionID: "s", Credential: aad.Credential(), Endpoint: server.URL})
		Expect(err).NotTo(HaveOccurred())
	})
	ref := func(name string) azure.ResourceRef { return azure.ResourceRef{ResourceGroup: "g", Name: name} }

	It("creates a network once, and never writes over it", func(ctx SpecContext) {
		main := azure.VirtualNetwork{ResourceRef: ref("main"), Location: "westeurope", CIDRs: []string{"10.0.0.0/16"}}
		Expect(client.CreateVirtualNetwork(ctx, main)).To(Equal(network))
		answers["GET "+network] = `{"id":"` + network + `","properties":{"provisioningState":"Succeeded"}}`
		Expect(client.CreateVirtualNetwork(ctx, main)).To(Equal(network))
		Expect(asked).To(Equal([]string{"GET " + network, "PUT " + network, "GET " + network}))
		answers["GET "+network] = `{"id":"` + network + `","properties":{"provisioningState":"Failed"}}`
		_, err := client.CreateVirtualNetwork(ctx, main)
		Expect(err).To(MatchError(ContainSubstring("Failed")))
		answers["GET "+network] = `{"id":"` + network + `","properties":{}}`
		Expect(client.CreateVirtualNetwork(ctx, main)).To(Equal(network))
		Expect(bodies).To(Equal([]map[string]any{{"location": "westeurope", "properties": map[string]any{"addressSpace": map[string]any{"addressPrefixes": []any{"10.0.0.0/16"}}}}}))
	})

	It("returns an ID that a role can be given on, also when Azure leaves it out", func(ctx SpecContext) {
		id := strings.Replace(network, "/g/", "/équipe/", 1)
		answers["PUT "+id] = `{"properties":{"provisioningState":"Succeeded"}}`
		Expect(client.CreateVirtualNetwork(ctx, azure.VirtualNetwork{ResourceRef: azure.ResourceRef{ResourceGroup: "équipe", Name: "main"}, Location: "westeurope", CIDRs: []string{"10.0.0.0/16"}})).To(Equal(id))
	})

	It("waits until a resource is there, and says when it does not come", func(ctx SpecContext) {
		answers["PUT "+network] = `{"id":"` + network + `","properties":{"provisioningState":"Updating"}}`
		answers["GET "+network+"/subnets/broker"] = `{"id":"subnet","properties":{"provisioningState":"Succeeded"}}`
		answers["PUT "+network+"/subnets/broker"] = `{"id":"subnet","properties":{"provisioningState":"Updating"}}`
		subnet := azure.Subnet{Network: ref("main"), Name: "broker", CIDR: "10.0.1.0/24", SecurityGroupID: "nsg", Delegation: "Microsoft.App/environments"}
		Expect(client.PutSubnet(ctx, subnet)).To(Equal("subnet"))
		Expect(bodies[0]).To(Equal(map[string]any{"properties": map[string]any{"addressPrefix": "10.0.1.0/24", "defaultOutboundAccess": false, "networkSecurityGroup": map[string]any{"id": "nsg"},
			"delegations": []any{map[string]any{"name": "Microsoft.App.environments", "properties": map[string]any{"serviceName": "Microsoft.App/environments"}}}}}))
		answers["GET "+network+"/subnets/broker"] = `{"properties":{"provisioningState":"Failed"}}`
		_, err := client.PutSubnet(ctx, subnet)
		Expect(err).To(MatchError(ContainSubstring("Failed")))
	})

	It("sets the rules of a security group, and a private way to a vault", func(ctx SpecContext) {
		_, err := client.PutSecurityGroup(ctx, azure.SecurityGroup{ResourceRef: ref("broker"), Location: "westeurope", Rules: []azure.SecurityRule{
			{Name: "https", Priority: 100, Protocol: "Tcp", Source: "10.0.0.0/8", Destination: "*", Ports: []string{"443"}},
			{Name: "nothing-out", Priority: 4096, Outbound: true, Deny: true, Protocol: "*", Source: "*", Destination: "Internet", Ports: []string{"*"}}}})
		Expect(err).NotTo(HaveOccurred())
		_, err = client.PutPrivateEndpoint(ctx, azure.PrivateEndpoint{ResourceRef: ref("vault"), Location: "westeurope", SubnetID: "subnet", TargetID: "vault-id", Group: "vault"})
		Expect(err).NotTo(HaveOccurred())
		rule := func(name, direction, access, protocol, source, destination, port string, priority float64) any {
			return map[string]any{"name": name, "properties": map[string]any{"priority": priority, "direction": direction, "access": access, "protocol": protocol,
				"sourceAddressPrefix": source, "sourcePortRange": "*", "destinationAddressPrefix": destination, "destinationPortRanges": []any{port}}}
		}
		Expect(bodies).To(Equal([]map[string]any{
			{"location": "westeurope", "properties": map[string]any{"securityRules": []any{
				rule("https", "Inbound", "Allow", "Tcp", "10.0.0.0/8", "*", "443", 100), rule("nothing-out", "Outbound", "Deny", "*", "*", "Internet", "*", 4096)}}},
			{"location": "westeurope", "properties": map[string]any{"subnet": map[string]any{"id": "subnet"}, "privateLinkServiceConnections": []any{
				map[string]any{"name": "vault", "properties": map[string]any{"privateLinkServiceId": "vault-id", "groupIds": []any{"vault"}}}}}},
		}))
	})

	It("creates a vault that roles alone open and nobody can purge", func(ctx SpecContext) {
		id := group + "Microsoft.KeyVault/vaults/access"
		answers["GET "+id] = `{"properties":{"vaultUri":"https://access.vault.azure.net/"}}`
		Expect(client.PutKeyVault(ctx, azure.KeyVault{ResourceRef: ref("access"), Location: "westeurope", TenantID: "t", Premium: true})).To(Equal("https://access.vault.azure.net/"))
		Expect(bodies).To(Equal([]map[string]any{{"location": "westeurope", "properties": map[string]any{"tenantId": "t", "sku": map[string]any{"family": "A", "name": "premium"}, "publicNetworkAccess": "Disabled", "accessPolicies": []any{},
			"enableRbacAuthorization": true, "enableSoftDelete": true, "softDeleteRetentionInDays": 90.0, "enablePurgeProtection": true}}}))
	})

	It("asks for nothing that is incomplete", func(ctx SpecContext) {
		_, err := client.CreateVirtualNetwork(ctx, azure.VirtualNetwork{ResourceRef: ref("main")})
		Expect(err).To(HaveOccurred())
		_, err = client.PutSubnet(ctx, azure.Subnet{Network: ref("main"), Name: "a"})
		Expect(err).To(HaveOccurred())
		_, err = client.PutSecurityGroup(ctx, azure.SecurityGroup{ResourceRef: ref("a"), Rules: []azure.SecurityRule{{Name: "all"}}})
		Expect(err).To(HaveOccurred())
		_, err = client.PutPrivateEndpoint(ctx, azure.PrivateEndpoint{ResourceRef: azure.ResourceRef{Name: "a"}})
		Expect(err).To(HaveOccurred())
		_, err = client.PutKeyVault(ctx, azure.KeyVault{ResourceRef: ref("a")})
		Expect(err).To(HaveOccurred())
		Expect(asked).To(BeEmpty())
	})
})

var _ = Describe("Vault keys", func() {
	It("creates a key that only signs, reads it and signs", func(ctx SpecContext) {
		const bundle = `{"key":{"kid":"https://v.vault.azure.net/keys/signing/v1","kty":"RSA","n":"AQAB","e":"AQAB"}}`
		var asked []string
		var bodies []string
		answer, status := bundle, http.StatusOK
		aad := newFakeAAD()
		DeferCleanup(aad.Close)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			body, err := io.ReadAll(r.Body)
			Expect(err).NotTo(HaveOccurred())
			asked, bodies = append(asked, r.Method+" "+r.URL.RequestURI()), append(bodies, string(body))
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer)
		}))
		DeferCleanup(server.Close)
		client, err := azure.NewKeyVaultClient(azure.KeyVaultOptions{VaultURL: server.URL, Credential: aad.Credential(), Scope: "s"})
		Expect(err).NotTo(HaveOccurred())

		made, err := client.CreateSigningKey(ctx, "signing", azure.KeyRSAHSM)
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{made.Name, made.Version, made.Public.N.Int64(), made.Public.E}).To(Equal([]any{"signing", "v1", int64(65537), 65537}))
		Expect(client.GetKey(ctx, "signing")).To(Equal(made))
		answer = `{"value":"c2ln"}`
		Expect(client.Sign(ctx, azure.KeyOperation{Name: "signing", Version: "v1", Algorithm: azure.AlgRS256, Value: []byte("d")})).To(Equal([]byte("sig")))
		Expect(asked).To(Equal([]string{"POST /keys/signing/create?api-version=7.4", "GET /keys/signing?api-version=7.4", "POST /keys/signing/v1/sign?api-version=7.4"}))
		Expect(bodies[0]).To(MatchJSON(`{"kty":"RSA-HSM","key_size":2048,"key_ops":["sign","verify"]}`))
		Expect(bodies[2]).To(MatchJSON(`{"alg":"RS256","value":"ZA"}`))

		answer = `{"key":{"kid":"https://v.vault.azure.net/keys/signing/v1","kty":"EC"}}`
		_, err = client.GetKey(ctx, "signing")
		Expect(err).To(MatchError(ContainSubstring("not an RSA key")))
		_, err = client.CreateSigningKey(ctx, "signing", "EC")
		Expect(err).To(HaveOccurred())
		status, asked = http.StatusBadGateway, nil
		_, err = client.CreateSigningKey(ctx, "signing", azure.KeyRSA)
		Expect(err).To(HaveOccurred())
		Expect(asked).To(HaveLen(1), "a second try could make a second version")
		_, err = azure.NewKeyVaultClient(azure.KeyVaultOptions{VaultURL: "http://v.vault.azure.net", Credential: aad.Credential()})
		Expect(err).To(MatchError(ContainSubstring("https")))
	})
})
