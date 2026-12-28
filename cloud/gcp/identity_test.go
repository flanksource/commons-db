package gcp_test

import (
	"context"
	"encoding/base64"
	"errors"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"golang.org/x/oauth2"

	"github.com/flanksource/commons-db/cloud/gcp"
)

var _ = Describe("Metadata", func() {
	var (
		api     *fakeAPI
		answers map[string]string
		flavor  string
	)
	BeforeEach(func() {
		flavor = "Google"
		answers = map[string]string{
			"project/project-id": "p", "project/numeric-project-id": "123", "instance/id": "42", "instance/zone": "projects/123/zones/europe-west1-b",
			"instance/service-accounts/default/email": "vm@p.iam.gserviceaccount.com", "instance/service-accounts/default/identity": "the.jwt",
			"instance/network-interfaces/": `[{"network":"projects/123/networks/main","ip":"10.0.0.2","subnetmask":"255.255.240.0","gateway":"10.0.0.1","accessConfigs":[{"externalIp":"203.0.113.7","type":"ONE_TO_ONE_NAT"}]}]`,
		}
		api = newFakeAPI(func(w http.ResponseWriter, r *http.Request, _ []byte) {
			defer GinkgoRecover()
			Expect(r.Header.Get("Metadata-Flavor")).To(Equal("Google"))
			w.Header().Set("Metadata-Flavor", flavor)
			answer, ok := answers[strings.TrimPrefix(r.URL.Path, "/computeMetadata/v1/")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(answer))
		})
		DeferCleanup(api.Close)
	})
	metadata := func() *gcp.Metadata {
		GinkgoHelper()
		m, err := gcp.NewMetadata(api.URL)
		Expect(err).NotTo(HaveOccurred())
		return m
	}

	It("says what and where the instance is, and asks for nothing else", func(ctx SpecContext) {
		instance, err := metadata().Instance(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(instance.Interfaces).To(HaveLen(1))
		Expect(instance.Interfaces[0].AccessConfigs[0].ExternalIP).To(Equal("203.0.113.7"))
		instance.Interfaces[0].AccessConfigs = nil
		Expect(*instance).To(Equal(gcp.Instance{ProjectID: "p", ProjectNumber: "123", ID: "42", Zone: "europe-west1-b", ServiceAccount: "vm@p.iam.gserviceaccount.com",
			Interfaces: []gcp.NetworkInterface{{Network: "projects/123/networks/main", IP: "10.0.0.2", SubnetMask: "255.255.240.0", Gateway: "10.0.0.1"}}}))
		for _, request := range api.Requests() {
			Expect(request.Path).NotTo(ContainSubstring("attributes"))
			Expect(request.Path).NotTo(HaveSuffix("/instance/"))
		}
		delete(answers, "instance/service-accounts/default/email")
		instance, err = metadata().Instance(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(instance.ServiceAccount).To(BeEmpty())
		delete(answers, "instance/id")
		_, err = metadata().Instance(ctx)
		Expect(gcp.IsNotFound(err)).To(BeTrue(), "%v", err)
	})

	It("is not told its network in a GKE pod", func(ctx SpecContext) {
		// What the GKE metadata server has, by its documentation.
		delete(answers, "instance/network-interfaces/")
		Expect(metadata().Instance(ctx)).To(Equal(&gcp.Instance{ProjectID: "p", ProjectNumber: "123", ID: "42", Zone: "europe-west1-b", ServiceAccount: "vm@p.iam.gserviceaccount.com"}))
	})

	It("proves to an audience what the instance is", func(ctx SpecContext) {
		Expect(metadata().InstanceToken(ctx, "https://broker.example.com")).To(Equal("the.jwt"))
		Expect(api.Requests()[0].Query).To(Equal(map[string][]string{"audience": {"https://broker.example.com"}, "format": {"full"}}))
		_, err := metadata().InstanceToken(ctx, "")
		Expect(err).To(HaveOccurred())
	})

	It("gives an access token of the instance's own account", func(ctx SpecContext) {
		const path = "instance/service-accounts/default/token"
		answers[path] = `{"access_token":"ya29","expires_in":3599,"token_type":"Bearer"}`
		token, err := metadata().AccessToken(ctx, []string{gcp.ScopeKMS, gcp.ScopePubSub})
		Expect(err).NotTo(HaveOccurred())
		Expect(token.AccessToken).To(Equal("ya29"))
		Expect(token.Expiry).To(BeTemporally("~", time.Now().Add(time.Hour), 10*time.Second))
		Expect(api.Requests()[0].Query).To(Equal(map[string][]string{"scopes": {gcp.ScopeKMS + "," + gcp.ScopePubSub}}))
		answers[path] = `{"access_token":"ya29"}`
		_, err = metadata().AccessToken(ctx, []string{gcp.ScopeKMS})
		Expect(err).To(MatchError(And(ContainSubstring("no access token that expires"), Not(ContainSubstring("ya29")))))
		_, err = metadata().AccessToken(ctx, nil)
		Expect(err).To(MatchError(ContainSubstring("needs scopes")))
	})

	It("does not believe a server that is not one", func(ctx SpecContext) {
		flavor = ""
		_, err := metadata().Get(ctx, "instance/id")
		Expect(err).To(MatchError(ContainSubstring("not from a metadata server")))
	})

	It("is found through the environment", func(ctx SpecContext) {
		GinkgoT().Setenv(gcp.MetadataHostEnv, strings.TrimPrefix(api.URL, "http://"))
		m, err := gcp.NewMetadata("")
		Expect(err).NotTo(HaveOccurred())
		Expect(m.Get(ctx, "project/project-id")).To(Equal("p"))
	})
})

var _ = Describe("Workload identity", func() {
	const provider = "projects/123/locations/global/workloadIdentityPools/telltale/providers/broker"
	var api *fakeAPI

	BeforeEach(func() {
		api = newFakeAPI(func(w http.ResponseWriter, r *http.Request, _ []byte) {
			if r.URL.Path == "/token" {
				writeJSON(w, 200, `{"access_token":"federated","issued_token_type":"urn:ietf:params:oauth:token-type:access_token","token_type":"Bearer","expires_in":3600}`)
				return
			}
			writeJSON(w, 200, `{"accessToken":"impersonated","expireTime":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}`)
		})
		DeferCleanup(api.Close)
	})
	setup := func() gcp.WorkloadIdentityOptions {
		return gcp.WorkloadIdentityOptions{Provider: provider, Scopes: []string{gcp.ScopeCloudPlatform}, STSEndpoint: api.URL + "/token", CredentialsEndpoint: api.URL + "/generate",
			Token: func(context.Context) (string, error) { return "the.jwt", nil }}
	}

	It("trades a token for that of a service account", func(ctx SpecContext) {
		options := setup()
		options.ServiceAccount, options.Lifetime = "reader@p.iam.gserviceaccount.com", 10*time.Minute
		source, err := gcp.WorkloadIdentityTokenSource(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		token, err := source.Token()
		Expect(err).NotTo(HaveOccurred())
		Expect(token.AccessToken).To(Equal("impersonated"))

		requests := api.Requests()
		Expect(requests).To(HaveLen(2))
		form, err := url.ParseQuery(string(requests[0].Body))
		Expect(err).NotTo(HaveOccurred())
		Expect(form.Get("audience")).To(Equal("//iam.googleapis.com/" + provider))
		Expect(form.Get("subject_token")).To(Equal("the.jwt"))
		Expect(form.Get("subject_token_type")).To(Equal("urn:ietf:params:oauth:token-type:jwt"))
		Expect(requests[1].Header.Get("Authorization")).To(Equal("Bearer federated"))
		Expect(jsonBody(requests[1])).To(Equal(map[string]any{"lifetime": "600s", "scope": []any{gcp.ScopeCloudPlatform}}))
	})

	It("goes through the caller's own HTTP client", func(ctx SpecContext) {
		used := errors.New("the caller's transport")
		own := &http.Client{Transport: roundTripper(func(*http.Request) (*http.Response, error) { return nil, used })}
		source, err := gcp.WorkloadIdentityTokenSource(context.WithValue(ctx, oauth2.HTTPClient, own), setup())
		Expect(err).NotTo(HaveOccurred())
		_, err = source.Token()
		Expect(err).To(MatchError(ContainSubstring(used.Error())))
		Expect(own.CheckRedirect).To(BeNil())
	})

	It("limits the time of any client of the caller", func(ctx SpecContext) {
		var deadline bool
		own := &http.Client{Timeout: -1, Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
			_, deadline = r.Context().Deadline()
			return nil, errors.New("stop")
		})}
		for _, client := range []*http.Client{own, nil} {
			source, err := gcp.WorkloadIdentityTokenSource(context.WithValue(ctx, oauth2.HTTPClient, client), setup())
			Expect(err).NotTo(HaveOccurred())
			if client != nil {
				_, err = source.Token()
				Expect(err).To(HaveOccurred())
				Expect(deadline).To(BeTrue())
			}
		}
	})

	It("takes the token nowhere else", func(ctx SpecContext) {
		elsewhere := newFakeAPI(func(w http.ResponseWriter, _ *http.Request, _ []byte) { writeJSON(w, 200, `{}`) })
		DeferCleanup(elsewhere.Close)
		redirecting := httptest.NewServer(http.RedirectHandler(elsewhere.URL, http.StatusTemporaryRedirect))
		DeferCleanup(redirecting.Close)
		options := setup()
		options.STSEndpoint = redirecting.URL
		source, err := gcp.WorkloadIdentityTokenSource(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		_, err = source.Token()
		Expect(err).To(HaveOccurred())
		_, err = gcp.GetCaller(ctx, gcp.Options{Endpoint: redirecting.URL, TokenSource: staticToken(testToken)})
		Expect(err).To(HaveOccurred())
		Expect(elsewhere.Requests()).To(BeEmpty())
	})

	It("is the outside identity itself without a service account", func(ctx SpecContext) {
		source, err := gcp.WorkloadIdentityTokenSource(ctx, setup())
		Expect(err).NotTo(HaveOccurred())
		token, err := source.Token()
		Expect(err).NotTo(HaveOccurred())
		Expect(token.AccessToken).To(Equal("federated"))
		Expect(api.Requests()).To(HaveLen(1))
	})

	It("says when there is no token, and needs all that it is made of", func(ctx SpecContext) {
		failure := errors.New("no broker")
		options := setup()
		options.Token = func(context.Context) (string, error) { return "", failure }
		source, err := gcp.WorkloadIdentityTokenSource(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		_, err = source.Token()
		Expect(err).To(MatchError(ContainSubstring("no broker")))
		for _, spoil := range []func(*gcp.WorkloadIdentityOptions){
			func(o *gcp.WorkloadIdentityOptions) { o.Provider = "telltale" }, func(o *gcp.WorkloadIdentityOptions) { o.Token = nil },
			func(o *gcp.WorkloadIdentityOptions) { o.Scopes = nil }, func(o *gcp.WorkloadIdentityOptions) { o.ServiceAccount = "a/../b" },
			func(o *gcp.WorkloadIdentityOptions) { o.STSEndpoint = "http://sts.example.com" },
			func(o *gcp.WorkloadIdentityOptions) { o.CredentialsEndpoint = "http://iam.example.com" },
		} {
			options := setup()
			spoil(&options)
			_, err := gcp.WorkloadIdentityTokenSource(ctx, options)
			Expect(err).To(HaveOccurred())
		}
		Expect(api.Requests()).To(BeEmpty())
	})
})

var _ = Describe("GetCaller", func() {
	It("asks who a token is for, without the token in the address", func(ctx SpecContext) {
		answer := `{"azp":"42","aud":"42","scope":"a b","exp":"1","expires_in":"3599","email":"reader@p.iam.gserviceaccount.com","email_verified":"true","access_type":"online"}`
		api := newFakeAPI(func(w http.ResponseWriter, _ *http.Request, _ []byte) { writeJSON(w, 200, answer) })
		DeferCleanup(api.Close)
		caller, err := gcp.GetCaller(ctx, options(api))
		Expect(err).NotTo(HaveOccurred())
		Expect(*caller).To(Equal(gcp.Caller{Email: "reader@p.iam.gserviceaccount.com", Subject: "42", Scope: "a b"}))
		Expect(caller.ServiceAccount()).To(BeTrue())
		request := api.Requests()[0]
		Expect(request.Method).To(Equal(http.MethodPost))
		Expect(request.Query).To(BeEmpty())
		Expect(string(request.Body)).To(Equal("access_token=" + testToken))
		answer = `{"azp":"cli.apps.googleusercontent.com","aud":"cli.apps.googleusercontent.com","sub":"7","email":"ada@example.com"}`
		caller, err = gcp.GetCaller(ctx, options(api))
		Expect(err).NotTo(HaveOccurred())
		Expect(*caller).To(Equal(gcp.Caller{Email: "ada@example.com", Subject: "7"}))
		Expect(caller.ServiceAccount()).To(BeFalse())
		answer = `{"azp":"42","aud":"42","scope":"https://www.googleapis.com/auth/cloud-platform"}`
		_, err = gcp.GetCaller(ctx, options(api))
		Expect(err).To(MatchError(ContainSubstring(gcp.ScopeUserEmail)))
		_, err = gcp.GetCaller(ctx, gcp.Options{Endpoint: "http://oauth2.example.com", TokenSource: staticToken(testToken)})
		Expect(err).To(MatchError(ContainSubstring("https")))
		_, err = gcp.GetCaller(ctx, gcp.Options{Endpoint: api.URL})
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("KMS keys", func() {
	const (
		ring    = "projects/p/locations/europe-west1/keyRings/access"
		key     = ring + "/cryptoKeys/signing"
		version = key + "/cryptoKeyVersions/1"
	)
	var (
		api     *fakeAPI
		answers map[string]string
	)
	checksum := func(data string) string {
		return strconv.FormatUint(uint64(crc32.Checksum([]byte(data), crc32.MakeTable(crc32.Castagnoli))), 10)
	}
	BeforeEach(func() {
		answers = map[string]string{}
		api = newFakeAPI(func(w http.ResponseWriter, r *http.Request, _ []byte) {
			answer, ok := answers[r.Method+" "+r.URL.Path]
			if !ok {
				answer = `{}`
			}
			writeJSON(w, 200, answer)
		})
		DeferCleanup(api.Close)
	})
	client := func() *gcp.KMSClient {
		GinkgoHelper()
		c, err := gcp.NewKMSClient(options(api))
		Expect(err).NotTo(HaveOccurred())
		return c
	}

	It("creates a key to sign with, and lets a member use it", func(ctx SpecContext) {
		made := `{"name":"` + key + `","purpose":"ASYMMETRIC_SIGN","versionTemplate":{"algorithm":"RSA_SIGN_PKCS1_2048_SHA256","protectionLevel":"HSM"}}`
		answers["POST /v1/"+ring+"/cryptoKeys"], answers["GET /v1/"+key] = made, made
		answers["GET /v1/"+key+":getIamPolicy"] = `{"etag":"BwX"}`
		answers["GET /v1/"+version+"/publicKey"] = `{"pem":"PEM"}`
		want := gcp.CryptoKey{Name: key, Purpose: gcp.KeySign, Template: &gcp.CryptoKeyVersion{Algorithm: gcp.KeyRS256, ProtectionLevel: gcp.KeyHSM}}

		Expect(client().CreateKeyRing(ctx, ring)).To(Succeed())
		Expect(client().CreateCryptoKey(ctx, want)).To(Equal(&want))
		Expect(client().GetCryptoKey(ctx, key)).To(Equal(&want))
		policy, err := client().GetKeyPolicy(ctx, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(policy.Grant("roles/cloudkms.signer", "serviceAccount:a")).To(BeTrue())
		Expect(client().SetKeyPolicy(ctx, key, *policy)).To(Succeed())
		Expect(client().GetPublicKey(ctx, version)).To(Equal("PEM"))

		requests := api.Requests()
		Expect(requests[0].Path + "?" + requests[0].Query["keyRingId"][0]).To(Equal("/v1/projects/p/locations/europe-west1/keyRings?access"))
		Expect(requests[1].Query).To(HaveKeyWithValue("cryptoKeyId", []string{"signing"}))
		Expect(jsonBody(requests[1])).To(Equal(map[string]any{"purpose": "ASYMMETRIC_SIGN", "versionTemplate": map[string]any{"algorithm": "RSA_SIGN_PKCS1_2048_SHA256", "protectionLevel": "HSM"}}))
		Expect(jsonBody(requests[4])["policy"]).To(HaveKeyWithValue("etag", "BwX"))
	})

	It("signs a digest, and does not pass on what was damaged", func(ctx SpecContext) {
		digest := []byte(strings.Repeat("d", 32))
		signed := base64.StdEncoding.EncodeToString([]byte("signature"))
		sign := "POST /v1/" + version + ":asymmetricSign"
		answers[sign] = `{"signature":"` + signed + `","signatureCrc32c":"` + checksum("signature") + `","verifiedDigestCrc32c":true}`
		Expect(client().Sign(ctx, version, digest)).To(Equal([]byte("signature")))
		Expect(jsonBody(api.Requests()[0])).To(Equal(map[string]any{"digest": map[string]any{"sha256": base64.StdEncoding.EncodeToString(digest)}, "digestCrc32c": checksum(string(digest))}))
		for _, damaged := range []string{
			`{"signature":"` + signed + `","signatureCrc32c":"1","verifiedDigestCrc32c":true}`,
			`{"signature":"` + signed + `","signatureCrc32c":"` + checksum("signature") + `"}`,
		} {
			answers[sign] = damaged
			_, err := client().Sign(ctx, version, digest)
			Expect(err).To(MatchError(ContainSubstring("damaged")))
		}
		_, err := client().Sign(ctx, version, []byte("short"))
		Expect(err).To(HaveOccurred())
	})

	It("asks nothing about a name that is not one", func(ctx SpecContext) {
		Expect(client().CreateKeyRing(ctx, key)).NotTo(Succeed())
		_, err := client().CreateCryptoKey(ctx, gcp.CryptoKey{Name: ring, Purpose: gcp.KeySign})
		Expect(err).To(HaveOccurred())
		_, err = client().GetPublicKey(ctx, key)
		Expect(err).To(HaveOccurred())
		_, err = client().GetCryptoKey(ctx, key+"/../x")
		Expect(err).To(HaveOccurred())
		Expect(api.Requests()).To(BeEmpty())
	})
})

var _ = Describe("Networks", func() {
	var (
		api     *fakeAPI
		answers map[string]string
	)
	BeforeEach(func() {
		answers = map[string]string{}
		api = newFakeAPI(func(w http.ResponseWriter, r *http.Request, _ []byte) {
			answer, ok := answers[r.Method+" "+strings.TrimPrefix(r.URL.Path, "/compute/v1/projects/p/")]
			if !ok {
				answer = `{"name":"operation-1","status":"DONE"}`
			}
			writeJSON(w, 200, answer)
		})
		DeferCleanup(api.Close)
	})
	client := func() *gcp.NetworksClient {
		GinkgoHelper()
		c, err := gcp.NewNetworksClient("p", options(api))
		Expect(err).NotTo(HaveOccurred())
		return c
	}
	lines := func() []string {
		var out []string
		for _, r := range api.Requests() {
			out = append(out, r.Method+" "+strings.TrimPrefix(r.Path, "/compute/v1/projects/p/"))
		}
		return out
	}

	It("creates a network with a subnetwork, and waits for both", func(ctx SpecContext) {
		answers["POST global/networks"] = `{"name":"operation-1","status":"RUNNING"}`
		answers["POST regions/europe-west1/subnetworks"] = `{"name":"operation-2","status":"PENDING","region":"https://www.googleapis.com/compute/v1/projects/p/regions/europe-west1"}`
		answers["GET global/networks/main"] = `{"name":"main","selfLink":"l"}`
		answers["GET regions/europe-west1/subnetworks/broker"] = `{"name":"broker","network":"https://www.googleapis.com/compute/v1/projects/p/global/networks/main","ipCidrRange":"10.0.0.0/24","privateIpGoogleAccess":true,"logConfig":{"enable":true}}`
		subnetwork := gcp.Subnetwork{Name: "broker", Region: "europe-west1", Network: "main", CIDR: "10.0.0.0/24", PrivateGoogleAccess: true, FlowLogs: true}
		Expect(client().CreateNetwork(ctx, gcp.Network{Name: "main"})).To(Succeed())
		Expect(client().CreateSubnetwork(ctx, subnetwork)).To(Succeed())
		Expect(client().GetNetwork(ctx, "main")).To(Equal(&gcp.Network{Name: "main", SelfLink: "l"}))
		Expect(client().GetSubnetwork(ctx, "europe-west1", "broker")).To(Equal(&subnetwork))
		Expect(client().DeleteSubnetwork(ctx, "europe-west1", "broker")).To(Succeed())
		Expect(client().DeleteNetwork(ctx, "main")).To(Succeed())
		Expect(lines()).To(Equal([]string{
			"POST global/networks", "POST global/operations/operation-1/wait",
			"POST regions/europe-west1/subnetworks", "POST regions/europe-west1/operations/operation-2/wait",
			"GET global/networks/main", "GET regions/europe-west1/subnetworks/broker",
			"DELETE regions/europe-west1/subnetworks/broker", "DELETE global/networks/main",
		}))
		Expect(jsonBody(api.Requests()[0])).To(Equal(map[string]any{"name": "main", "autoCreateSubnetworks": false}))
		Expect(jsonBody(api.Requests()[2])).To(Equal(map[string]any{"name": "broker", "network": "projects/p/global/networks/main", "ipCidrRange": "10.0.0.0/24",
			"privateIpGoogleAccess": true, "logConfig": map[string]any{"enable": true}}))
	})

	It("lets traffic in, and stops the rest from going out", func(ctx SpecContext) {
		Expect(client().CreateFirewall(ctx, gcp.Firewall{Name: "https", Network: "main", Direction: gcp.Ingress, Ranges: []string{"10.0.0.0/8"},
			Allowed: []gcp.Allowed{{Protocol: "tcp", Ports: []string{"443"}}}, TargetServiceAccounts: []string{"a"}, Priority: 900})).To(Succeed())
		Expect(client().CreateFirewall(ctx, gcp.Firewall{Name: "nothing-out", Network: "main", Direction: gcp.Egress, Ranges: []string{"0.0.0.0/0"}})).To(Succeed())
		Expect(client().DeleteFirewall(ctx, "https")).To(Succeed())
		requests := api.Requests()
		Expect(jsonBody(requests[0])).To(Equal(map[string]any{"name": "https", "network": "projects/p/global/networks/main", "direction": "INGRESS", "sourceRanges": []any{"10.0.0.0/8"},
			"allowed": []any{map[string]any{"IPProtocol": "tcp", "ports": []any{"443"}}}, "targetServiceAccounts": []any{"a"}, "priority": 900.0}))
		Expect(jsonBody(requests[1])).To(Equal(map[string]any{"name": "nothing-out", "network": "projects/p/global/networks/main", "direction": "EGRESS", "destinationRanges": []any{"0.0.0.0/0"},
			"denied": []any{map[string]any{"IPProtocol": "all"}}}))
	})

	It("asks for a change under one ID, and again when Google is busy", func(ctx SpecContext) {
		answers["POST global/networks"] = `{"name":"operation-1","status":"RUNNING"}`
		busy := 2
		api.Close()
		api = newFakeAPI(func(w http.ResponseWriter, r *http.Request, _ []byte) {
			if strings.HasSuffix(r.URL.Path, "/wait") && busy == 0 {
				writeJSON(w, 200, `{"name":"operation-1","status":"DONE"}`)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/wait") {
				busy--
			}
			writeJSON(w, 200, `{"name":"operation-1","status":"RUNNING"}`)
		})
		DeferCleanup(api.Close)
		began := time.Now()
		Expect(client().CreateNetwork(ctx, gcp.Network{Name: "main"})).To(Succeed())
		Expect(time.Since(began)).To(BeNumerically(">", 500*time.Millisecond))
		requests := api.Requests()
		Expect(requests).To(HaveLen(4))
		Expect(requests[0].Query["requestId"]).To(HaveExactElements(HaveLen(36)))
	})

	It("says why a change failed", func(ctx SpecContext) {
		answers["POST global/networks"] = `{"name":"operation-1","status":"RUNNING"}`
		answers["POST global/operations/operation-1/wait"] = `{"name":"operation-1","status":"DONE","httpErrorStatusCode":409,"error":{"errors":[{"code":"RESOURCE_ALREADY_EXISTS","message":"there"}]}}`
		err := client().CreateNetwork(ctx, gcp.Network{Name: "main"})
		Expect(gcp.IsConflict(err)).To(BeTrue(), "%v", err)
		Expect(err).To(MatchError(ContainSubstring("RESOURCE_ALREADY_EXISTS")))
	})

	It("asks for nothing that says too little", func(ctx SpecContext) {
		allowed := []gcp.Allowed{{Protocol: "tcp"}}
		for _, wrong := range []gcp.Firewall{
			{Name: "a", Network: "main", Direction: gcp.Ingress, Allowed: allowed}, {Name: "a", Network: "main", Direction: "in", Ranges: []string{"10.0.0.0/8"}, Allowed: allowed},
			{Name: "a/b", Network: "main", Direction: gcp.Ingress, Ranges: []string{"10.0.0.0/8"}, Allowed: allowed},
		} {
			Expect(client().CreateFirewall(ctx, wrong)).NotTo(Succeed())
		}
		Expect(client().DeleteNetwork(ctx, "")).NotTo(Succeed())
		Expect(client().DeleteSubnetwork(ctx, "..", "a")).NotTo(Succeed())
		Expect(api.Requests()).To(BeEmpty())
		_, err := gcp.NewNetworksClient("", options(api))
		Expect(err).To(HaveOccurred())
	})
})

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
