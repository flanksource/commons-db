package context

import (
	gocontext "context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/commons/logger"
	"github.com/flanksource/commons/properties"
	"github.com/golang-jwt/jwt/v5"
	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/oauth2"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"

	dutyKubernetes "github.com/flanksource/commons-db/kubernetes"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

const oidcTestProvider = "projects/1/locations/global/workloadIdentityPools/pool/providers/acme"

// oidcTestJWT says who made it, and for whom.
func oidcTestJWT(from, audience string) string {
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"iss": from, "aud": audience}).SignedString([]byte("key"))
	Expect(err).NotTo(HaveOccurred())
	return token
}

// oidcWorld is every provider at once, and what each was asked for.
type oidcWorld struct {
	*httptest.Server
	exchanges []url.Values
	clients   []string
	lifetime  int
	refuse    bool
	// regions are those that the requests to AWS were signed for.
	regions []string
}

func (w *oidcWorld) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	defer ginkgo.GinkgoRecover()
	Expect(r.ParseForm()).To(Succeed())
	give := func(token string) {
		if w.refuse {
			out.WriteHeader(http.StatusBadRequest)
			_, _ = out.Write([]byte(`{"error":"invalid_grant","error_description":"saw ` + r.Form.Get("subject_token") + `"}`))
			return
		}
		_ = json.NewEncoder(out).Encode(map[string]any{"access_token": token, "token_type": "Bearer", "expires_in": w.lifetime,
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token"})
	}
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		_ = json.NewEncoder(out).Encode(map[string]string{"issuer": w.URL, "token_endpoint": w.URL + "/token"})
	case "/token", "/v1/token", "/tenant/oauth2/v2.0/token":
		w.exchanges = append(w.exchanges, r.PostForm)
		client, secret, _ := r.BasicAuth()
		w.clients = append(w.clients, client+":"+secret)
		give(fmt.Sprintf("access-%d", len(w.exchanges)))
	case "/computeMetadata/v1/instance/service-accounts/default/identity":
		out.Header().Set("Metadata-Flavor", "Google")
		_, _ = out.Write([]byte(oidcTestJWT("gcp", r.Form.Get("audience"))))
	case "/computeMetadata/v1/instance/service-accounts/default/token":
		out.Header().Set("Metadata-Flavor", "Google")
		give("google " + r.Form.Get("scopes"))
	case "/msi":
		Expect(r.Header.Get("X-IDENTITY-HEADER")).To(Equal("header"))
		give(oidcTestJWT("azure", r.Form.Get("resource")))
	case "/pod-identity":
		_ = json.NewEncoder(out).Encode(map[string]string{"AccessKeyId": "AKIAEXAMPLE", "SecretAccessKey": "example", "Token": "example", "Expiration": time.Now().Add(time.Hour).Format(time.RFC3339)})
	case "/latest/api/token":
		Expect(r.Method).To(Equal(http.MethodPut))
		_, _ = out.Write([]byte("session"))
	case "/latest/meta-data/iam/security-credentials/", "/latest/meta-data/iam/security-credentials/node", "/latest/dynamic/instance-identity/document":
		// Only IMDSv2 has a session.
		Expect(r.Header.Get("X-aws-ec2-metadata-token")).To(Equal("session"))
		_, _ = out.Write([]byte(map[string]string{
			"/latest/meta-data/iam/security-credentials/":     "node",
			"/latest/meta-data/iam/security-credentials/node": `{"Code":"Success","AccessKeyId":"ASIAINSTANCE","SecretAccessKey":"example","Token":"example","Expiration":"` + time.Now().Add(time.Hour).Format(time.RFC3339) + `"}`,
			"/latest/dynamic/instance-identity/document":      `{"region":"ap-south-1"}`,
		}[r.URL.Path]))
	case "/":
		Expect(r.PostForm.Get("Action")).To(Equal("GetWebIdentityToken"))
		signature := r.Header.Get("Authorization")
		from := "eks"
		if strings.Contains(signature, "Credential=ASIAINSTANCE/") {
			from = "ec2"
		}
		w.regions = append(w.regions, strings.Split(signature, "/")[2])
		_, _ = fmt.Fprintf(out, `<R><GetWebIdentityTokenResult><WebIdentityToken>%s</WebIdentityToken><Expiration>2030-01-01T00:00:00Z</Expiration></GetWebIdentityTokenResult></R>`, oidcTestJWT(from, r.PostForm.Get("Audience.member.1")))
	default:
		out.WriteHeader(http.StatusNotFound)
	}
}

// RoundTrip takes what is meant for Google to the server.
func (w *oidcWorld) RoundTrip(r *http.Request) (*http.Response, error) {
	Expect(r.URL.Host).To(Equal("sts.googleapis.com"))
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = "http", strings.TrimPrefix(w.URL, "http://")
	return http.DefaultTransport.RoundTrip(r)
}

var _ = ginkgo.Describe("an oidc lookup", func() {
	var (
		world  *oidcWorld
		ctx    Context
		tokens string
	)

	setProperty := func(name, value string) {
		properties.Set(name, value)
		propertyCache.Flush()
	}

	ginkgo.BeforeEach(func() {
		envCache.Flush()
		world = &oidcWorld{lifetime: 3600}
		world.Server = httptest.NewServer(world)
		oidcSTSEndpoint = world.URL
		tokens = ginkgo.GinkgoT().TempDir()
		setProperty(oidcTokenDirsProperty, tokens)
		ginkgo.DeferCleanup(func() {
			world.Close()
			oidcSTSEndpoint = ""
			setProperty(oidcTokenDirsProperty, "")
			envCache.Flush()
		})
		for name, value := range map[string]string{
			"GCE_METADATA_HOST": strings.TrimPrefix(world.URL, "http://"), "IDENTITY_ENDPOINT": world.URL + "/msi", "IDENTITY_HEADER": "header",
			"AWS_REGION": "eu-west-1", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI": "", "AWS_CONTAINER_CREDENTIALS_FULL_URI": world.URL + "/pod-identity",
			"AWS_DEFAULT_REGION": "", "AWS_EC2_METADATA_SERVICE_ENDPOINT": world.URL, "AWS_EC2_METADATA_DISABLED": "",
			"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": "", "AZURE_FEDERATED_TOKEN_FILE": "", "AZURE_CLIENT_ID": "",
		} {
			ginkgo.GinkgoT().Setenv(name, value)
		}

		clientset := fake.NewSimpleClientset(
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "sts", Namespace: "prod"}, Data: map[string][]byte{"key": []byte("s3cret")}},
		)
		clientset.PrependReactor("create", "serviceaccounts", func(action ktesting.Action) (bool, runtime.Object, error) {
			request := action.(ktesting.CreateAction).GetObject().(*authenticationv1.TokenRequest)
			return true, &authenticationv1.TokenRequest{Status: authenticationv1.TokenRequestStatus{
				Token: oidcTestJWT("kubernetes "+action.GetNamespace(), strings.Join(request.Spec.Audiences, " ")), ExpirationTimestamp: metav1.NewTime(time.Now().Add(time.Hour)),
			}}, nil
		})
		client := dutyKubernetes.NewKubeClient(logger.GetLogger("test"), clientset, &rest.Config{Host: "https://cluster", BearerToken: "principal"})
		ctx = NewContext(gocontext.WithValue(gocontext.Background(), oauth2.HTTPClient, &http.Client{Transport: world})).WithLocalKubernetes(client)
	})

	lookup := func(source types.OIDCSource) (string, error) {
		return ctx.Lookup("prod").WithOIDC(source).GetString()
	}
	serviceAccount := types.OIDCIdentity{Audience: "sts", ServiceAccount: &types.OIDCServiceAccount{Name: "reader"}}
	exchange := func() *types.OIDCExchange { return &types.OIDCExchange{Issuer: world.URL} }

	// Each identity, and who its token is from.
	identities := map[string]types.OIDCIdentity{
		"kubernetes prod": {ServiceAccount: &types.OIDCServiceAccount{Name: "reader"}},
		"eks":             {EKSPodIdentity: &types.OIDCEKSPodIdentity{}},
		"ec2":             {EC2Instance: &types.OIDCEC2Instance{}},
		"gcp":             {GCP: &types.OIDCGCPIdentity{}},
		"azure":           {Azure: &types.OIDCAzureIdentity{}},
		"file":            {SPIFFE: &types.OIDCSPIFFE{TokenFile: "svid"}},
	}
	for from, identity := range identities {
		ginkgo.It("exchanges the identity of "+from+" with every target", func() {
			audience := "https://chosen.acme.dev"
			identity := identity
			if from == "file" {
				identity.SPIFFE = &types.OIDCSPIFFE{TokenFile: filepath.Join(tokens, "svid")}
				Expect(os.WriteFile(identity.SPIFFE.TokenFile, []byte(oidcTestJWT("file", audience)+"\n"), 0o600)).To(Succeed())
			} else {
				identity.Audience = audience
			}
			want := oidcTestJWT(from, audience)

			Expect(lookup(types.OIDCSource{Identity: identity, Exchange: &types.OIDCExchange{Issuer: world.URL, Audience: "orders", Scopes: []string{"read", "write"}}})).To(Equal("access-1"))
			Expect(world.exchanges[0]).To(Equal(url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "audience": {"orders"}, "scope": {"read write"},
				"subject_token": {want}, "subject_token_type": {"urn:ietf:params:oauth:token-type:jwt"}}))

			Expect(lookup(types.OIDCSource{Identity: identity, GCP: &types.OIDCGCPTarget{Provider: oidcTestProvider}})).To(Equal("access-2"))
			Expect(world.exchanges[1]).To(And(HaveKeyWithValue("subject_token", []string{want}), HaveKeyWithValue("audience", []string{"//iam.googleapis.com/" + oidcTestProvider}),
				HaveKeyWithValue("scope", []string{"https://www.googleapis.com/auth/cloud-platform"})))

			Expect(lookup(types.OIDCSource{Identity: identity, Azure: &types.OIDCAzureTarget{TenantID: "tenant", ClientID: "app", Scope: "https://vault.azure.net/.default", Authority: world.URL}})).To(Equal("access-3"))
			Expect(world.exchanges[2]).To(And(HaveKeyWithValue("client_assertion", []string{want}), HaveKeyWithValue("client_id", []string{"app"}), HaveKeyWithValue("scope", []string{"https://vault.azure.net/.default"})))
		})
	}

	ginkgo.It("has the audience that Google and Entra want", func() {
		identity := types.OIDCIdentity{ServiceAccount: serviceAccount.ServiceAccount}
		_, err := lookup(types.OIDCSource{Identity: identity, GCP: &types.OIDCGCPTarget{Provider: oidcTestProvider}})
		Expect(err).NotTo(HaveOccurred())
		_, err = lookup(types.OIDCSource{Identity: identity, Azure: &types.OIDCAzureTarget{TenantID: "tenant", ClientID: "app", Scope: "s", Authority: world.URL}})
		Expect(err).NotTo(HaveOccurred())
		Expect(world.exchanges[0].Get("subject_token")).To(Equal(oidcTestJWT("kubernetes prod", "https://iam.googleapis.com/"+oidcTestProvider)))
		Expect(world.exchanges[1].Get("client_assertion")).To(Equal(oidcTestJWT("kubernetes prod", "api://AzureADTokenExchange")))
	})

	ginkgo.It("takes the platform's own access token, with nothing to exchange", func() {
		Expect(lookup(types.OIDCSource{Identity: types.OIDCIdentity{GCP: &types.OIDCGCPIdentity{}}, GCP: &types.OIDCGCPTarget{Scopes: []string{"a", "b"}}})).To(Equal("google a,b"))
		Expect(lookup(types.OIDCSource{Identity: types.OIDCIdentity{Azure: &types.OIDCAzureIdentity{}}, Azure: &types.OIDCAzureTarget{Scope: "https://vault.azure.net/.default"}})).
			To(Equal(oidcTestJWT("azure", "https://vault.azure.net")))
		Expect(world.exchanges).To(BeEmpty())
	})

	ginkgo.It("is the workload identity of an AKS pod before a managed one", func() {
		file := filepath.Join(ginkgo.GinkgoT().TempDir(), "federated")
		Expect(os.WriteFile(file, []byte("the.federated.token"), 0o600)).To(Succeed())
		for name, value := range map[string]string{"AZURE_FEDERATED_TOKEN_FILE": file, "AZURE_TENANT_ID": "tenant", "AZURE_CLIENT_ID": "from-env", "AZURE_AUTHORITY_HOST": world.URL} {
			ginkgo.GinkgoT().Setenv(name, value)
		}
		Expect(lookup(types.OIDCSource{Identity: types.OIDCIdentity{Azure: &types.OIDCAzureIdentity{ClientID: "chosen"}}, Azure: &types.OIDCAzureTarget{Scope: "s"}})).To(Equal("access-1"))
		Expect(world.exchanges[0]).To(And(HaveKeyWithValue("client_id", []string{"chosen"}), HaveKeyWithValue("client_assertion", []string{"the.federated.token"})))
	})

	ginkgo.It("keeps a token for its namespace until it is invalidated", func() {
		source := types.OIDCSource{Identity: serviceAccount, Exchange: exchange()}
		for range 2 {
			Expect(GetOIDCTokenFromCache(ctx, "prod", source)).To(Equal("access-1"))
		}
		Expect(GetOIDCTokenFromCache(ctx, "dev", source)).To(Equal("access-2"))
		Expect(world.exchanges[1].Get("subject_token")).To(Equal(oidcTestJWT("kubernetes dev", "sts")))
		Expect(InvalidateConnectionSecrets(ctx, &models.Connection{Namespace: "prod", Password: source.String()})).To(Succeed())
		Expect(GetOIDCTokenFromCache(ctx, "prod", source)).To(Equal("access-3"))
		Expect(GetOIDCTokenFromCache(ctx, "dev", source)).To(Equal("access-2"))
	})

	ginkgo.It("does not keep a token that is almost over", func() {
		world.lifetime = 59
		_, err := lookup(types.OIDCSource{Identity: serviceAccount, Exchange: exchange()})
		Expect(err).To(MatchError(ContainSubstring("oidc(serviceaccount to exchange): the access token expires too soon")))
	})

	ginkgo.It("hydrates a connection, and proves its client with a secret", func() {
		target := exchange()
		target.ClientID, target.ClientSecretRef = "orders", &types.SecretKeySelector{LocalObjectReference: types.LocalObjectReference{Name: "sts"}, Key: "key"}
		stored := models.Connection{Name: "orders", Namespace: "prod", Type: models.ConnectionTypeHTTP, URL: "https://orders.acme.dev",
			Password: types.OIDCSource{Identity: serviceAccount, Exchange: target}.String()}
		ctx = ctx.WithConnectionResolver(func(_ Context, _ string) (*models.Connection, error) {
			out := stored
			return &out, nil
		})
		connection, err := HydrateConnectionByURL(ctx, "connection://prod/orders")
		Expect(err).NotTo(HaveOccurred())
		Expect(connection.Password).To(Equal("access-1"))
		Expect(world.clients).To(Equal([]string{"orders:s3cret"}))
	})

	ginkgo.It("says what the provider refused, and no token", func() {
		world.refuse = true
		_, err := lookup(types.OIDCSource{Identity: serviceAccount, Exchange: exchange()})
		Expect(err).To(MatchError(And(ContainSubstring("invalid_grant"), Not(ContainSubstring("saw")))))
	})

	ginkgo.It("does not exchange anything for a source that is not valid", func() {
		_, err := lookup(types.OIDCSource{Identity: serviceAccount})
		Expect(err).To(MatchError(ContainSubstring("exactly one target")))
		_, err = lookup(types.OIDCSource{Identity: serviceAccount, Exchange: &types.OIDCExchange{TokenURL: "http://sts.acme.dev/token"}})
		Expect(err).To(MatchError(ContainSubstring("https addresses")))
		Expect(world.exchanges).To(BeEmpty())
	})

	ginkgo.It("does not look for other AWS credentials than those of the pod", func() {
		ginkgo.GinkgoT().Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", "")
		ginkgo.GinkgoT().Setenv("AWS_ACCESS_KEY_ID", "AKIAEXAMPLE")
		ginkgo.GinkgoT().Setenv("AWS_SECRET_ACCESS_KEY", "example")
		_, err := lookup(types.OIDCSource{Identity: types.OIDCIdentity{Audience: "sts", EKSPodIdentity: &types.OIDCEKSPodIdentity{}}, Exchange: exchange()})
		Expect(err).To(MatchError(ContainSubstring("AWS_CONTAINER_CREDENTIALS")))
	})

	ginkgo.It("is an EC2 instance in the region it is told, or else in its own", func() {
		read := func(region string) {
			ginkgo.GinkgoHelper()
			_, err := lookup(types.OIDCSource{Identity: types.OIDCIdentity{Audience: "sts", EC2Instance: &types.OIDCEC2Instance{Region: region}}, Exchange: exchange()})
			Expect(err).NotTo(HaveOccurred())
			envCache.Flush()
		}
		read("us-east-2")
		read("")
		ginkgo.GinkgoT().Setenv("AWS_REGION", "")
		read("")
		Expect(world.regions).To(Equal([]string{"us-east-2", "eu-west-1", "ap-south-1"}))
	})

	ginkgo.It("does not look for other AWS credentials than those of the instance", func() {
		ginkgo.GinkgoT().Setenv("AWS_EC2_METADATA_DISABLED", "true")
		_, err := lookup(types.OIDCSource{Identity: types.OIDCIdentity{Audience: "sts", EC2Instance: &types.OIDCEC2Instance{}}, Exchange: exchange()})
		Expect(err).To(MatchError(ContainSubstring("IMDS disabled")))
		Expect(world.regions).To(BeEmpty())
	})

	ginkgo.Describe("with a token file", func() {
		read := func(name string) (string, error) {
			return lookup(types.OIDCSource{Identity: types.OIDCIdentity{ServiceAccount: &types.OIDCServiceAccount{TokenFile: name}}, Exchange: exchange()})
		}

		ginkgo.It("follows the links that Kubernetes makes in a volume", func() {
			Expect(os.Mkdir(filepath.Join(tokens, "..2026"), 0o700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(tokens, "..2026", "token"), []byte(oidcTestJWT("file", "sts")), 0o600)).To(Succeed())
			Expect(os.Symlink("..2026", filepath.Join(tokens, "..data"))).To(Succeed())
			Expect(os.Symlink("..data/token", filepath.Join(tokens, "token"))).To(Succeed())
			Expect(read(filepath.Join(tokens, "token"))).To(Equal("access-1"))
		})

		ginkgo.It("goes to a token URL without an issuer or a client, for an audience that is no URL", func() {
			file := filepath.Join(tokens, "broker")
			Expect(os.WriteFile(file, []byte(oidcTestJWT("file", "broker")), 0o600)).To(Succeed())
			world.lifetime = 900
			var stored types.EnvVar
			Expect(stored.Scan("oidc://serviceaccount?" + url.Values{"target": {"exchange"}, "token_file": {file}, "token_url": {world.URL + "/token"}, "audience": {"dns-sync"}}.Encode())).To(Succeed())
			for range 2 {
				Expect(GetEnvValueFromCache(ctx, stored, "prod")).To(Equal("access-1"))
			}
			Expect(world.exchanges).To(Equal([]url.Values{{"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "audience": {"dns-sync"},
				"subject_token": {oidcTestJWT("file", "broker")}, "subject_token_type": {"urn:ietf:params:oauth:token-type:jwt"}}}))
			Expect(world.clients).To(Equal([]string{":"}))
		})

		ginkgo.It("reads no other file", func() {
			elsewhere := filepath.Join(ginkgo.GinkgoT().TempDir(), "token")
			Expect(os.WriteFile(elsewhere, []byte(oidcTestJWT("file", "sts")), 0o600)).To(Succeed())
			link := filepath.Join(tokens, "link")
			Expect(os.Symlink(elsewhere, link)).To(Succeed())
			notJWT := filepath.Join(tokens, "password")
			Expect(os.WriteFile(notJWT, []byte("hunter2"), 0o600)).To(Succeed())
			for name, why := range map[string]string{
				elsewhere: "not in", link: "not in", filepath.Join(tokens, "missing"): "is not there", "token": "not an absolute path", notJWT: "has no JWT",
				tokens + "/../" + filepath.Base(filepath.Dir(elsewhere)) + "/token": "not in",
			} {
				_, err := read(name)
				Expect(err).To(MatchError(And(ContainSubstring(why), Not(ContainSubstring("hunter2")))), name)
			}
			Expect(world.exchanges).To(BeEmpty())
		})
	})
})
