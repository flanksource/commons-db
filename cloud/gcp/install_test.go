package gcp_test

import (
	"context"
	"net/http"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/cloud/gcp"
)

var _ = Describe("Installing in a project", func() {
	const (
		account  = "projects/p/serviceAccounts/reader@p.iam.gserviceaccount.com"
		pool     = "projects/123/locations/global/workloadIdentityPools/telltale"
		provider = pool + "/providers/broker"
	)
	var (
		api     *fakeAPI
		answers map[string]string
		status  int
	)

	BeforeEach(func() {
		answers, status = map[string]string{}, http.StatusOK
		api = newFakeAPI(func(w http.ResponseWriter, r *http.Request, _ []byte) {
			answer, ok := answers[r.Method+" "+r.URL.Path]
			if !ok {
				answer = `{}`
			}
			writeJSON(w, status, answer)
		})
		DeferCleanup(api.Close)
	})

	client := func() *gcp.IAMClient {
		GinkgoHelper()
		c, err := gcp.NewIAMClient(options(api))
		Expect(err).NotTo(HaveOccurred())
		return c
	}
	projects := func() *gcp.ProjectsClient {
		GinkgoHelper()
		c, err := gcp.NewProjectsClient(options(api))
		Expect(err).NotTo(HaveOccurred())
		return c
	}

	It("creates a service account and lets a principal act as it", func(ctx SpecContext) {
		answers["POST /v1/projects/p/serviceAccounts"] = `{"name":"` + account + `","email":"reader@p.iam.gserviceaccount.com","uniqueId":"42"}`
		answers["POST /v1/"+account+":getIamPolicy"] = `{"version":3,"etag":"BwX","bindings":[{"role":"r","members":["a"],"condition":{"title":"t","expression":"e"}}]}`

		made, err := client().CreateServiceAccount(ctx, "p", "reader", gcp.ServiceAccount{DisplayName: "Reader", Email: "ignored"})
		Expect(err).NotTo(HaveOccurred())
		Expect(*made).To(Equal(gcp.ServiceAccount{Name: account, Email: "reader@p.iam.gserviceaccount.com", UniqueID: "42"}))
		policy, err := client().GetServiceAccountPolicy(ctx, account)
		Expect(err).NotTo(HaveOccurred())
		Expect(policy.Grant("r", "b")).To(BeTrue())
		Expect(client().SetServiceAccountPolicy(ctx, account, *policy)).To(Succeed())

		requests := api.Requests()
		Expect(jsonBody(requests[0])).To(Equal(map[string]any{"accountId": "reader", "serviceAccount": map[string]any{"displayName": "Reader"}}))
		Expect(requests[1].Query).To(HaveKeyWithValue("options.requestedPolicyVersion", []string{"3"}))
		Expect(requests[1].Body).To(BeEmpty())
		Expect(jsonBody(requests[2])).To(Equal(map[string]any{"policy": map[string]any{"version": 3.0, "etag": "BwX", "bindings": []any{
			map[string]any{"role": "r", "members": []any{"a"}, "condition": map[string]any{"title": "t", "expression": "e"}},
			map[string]any{"role": "r", "members": []any{"b"}},
		}}}))
	})

	It("keeps what it does not know of a project's policy", func(ctx SpecContext) {
		answers["POST /v3/projects/p:getIamPolicy"] = `{"etag":"BwX","auditConfigs":[{"service":"allServices","auditLogConfigs":[{"logType":"DATA_READ"}]}]}`
		policy, err := projects().GetPolicy(ctx, "p")
		Expect(err).NotTo(HaveOccurred())
		Expect(projects().SetPolicy(ctx, "p", *policy)).To(Succeed())
		requests := api.Requests()
		Expect(jsonBody(requests[0])).To(Equal(map[string]any{"options": map[string]any{"requestedPolicyVersion": 3.0}}))
		Expect(jsonBody(requests[1])["policy"]).To(HaveKeyWithValue("auditConfigs", []any{map[string]any{"service": "allServices", "auditLogConfigs": []any{map[string]any{"logType": "DATA_READ"}}}}))
	})

	It("does not overwrite a policy that it has not read", func(ctx SpecContext) {
		Expect(projects().SetPolicy(ctx, "p", gcp.Policy{})).To(MatchError(ContainSubstring("etag")))
		Expect(client().SetServiceAccountPolicy(ctx, account, gcp.Policy{})).To(MatchError(ContainSubstring("etag")))
		Expect(api.Requests()).To(BeEmpty())
	})

	It("grants a role once", func() {
		read := gcp.Policy{Bindings: []gcp.Binding{{Role: "r", Members: []string{"a"}}}}
		Expect(read.Grant("r", "a")).To(BeFalse())
		Expect(read.Grant("r", "b")).To(BeTrue())
		Expect(read.Bindings).To(Equal([]gcp.Binding{{Role: "r", Members: []string{"a", "b"}}}))
	})

	It("trusts an OIDC issuer through a pool, and waits until it is there", func(ctx SpecContext) {
		answers["POST /v1/projects/123/locations/global/workloadIdentityPools"] = `{"name":"` + pool + `/operations/one"}`
		answers["GET /v1/"+pool+"/operations/one"] = `{"done":true}`
		answers["GET /v1/"+provider] = `{"name":"` + provider + `","state":"DELETED"}`

		operation, err := client().CreateWorkloadIdentityPool(ctx, gcp.WorkloadIdentityPool{Name: pool, DisplayName: "Telltale"})
		Expect(err).NotTo(HaveOccurred())
		Expect(client().Wait(ctx, operation)).To(Succeed())
		trusted := gcp.WorkloadIdentityProvider{Name: provider, AttributeMapping: map[string]string{"google.subject": "assertion.sub"}, AttributeCondition: "true",
			OIDC: gcp.OIDCSettings{IssuerURI: "https://broker.example.com", AllowedAudiences: []string{"a"}}}
		_, err = client().CreateWorkloadIdentityProvider(ctx, trusted)
		Expect(err).NotTo(HaveOccurred())
		_, err = client().UpdateWorkloadIdentityProvider(ctx, trusted)
		Expect(err).NotTo(HaveOccurred())
		found, err := client().GetWorkloadIdentityProvider(ctx, provider)
		Expect(err).NotTo(HaveOccurred())
		Expect(found.State).To(Equal(gcp.StateDeleted))

		requests := api.Requests()
		Expect(requests[0].Query).To(HaveKeyWithValue("workloadIdentityPoolId", []string{"telltale"}))
		Expect(jsonBody(requests[0])).To(Equal(map[string]any{"displayName": "Telltale"}))
		settings := map[string]any{"disabled": false, "attributeMapping": map[string]any{"google.subject": "assertion.sub"}, "attributeCondition": "true",
			"oidc": map[string]any{"issuerUri": "https://broker.example.com", "allowedAudiences": []any{"a"}}}
		Expect(requests[2].Path).To(Equal("/v1/" + pool + "/providers"))
		Expect(requests[2].Query).To(HaveKeyWithValue("workloadIdentityPoolProviderId", []string{"broker"}))
		Expect(jsonBody(requests[2])).To(Equal(settings))
		Expect(requests[3].Method + " " + requests[3].Path).To(Equal("PATCH /v1/" + provider))
		Expect(requests[3].Query["updateMask"]).To(HaveExactElements(ContainSubstring("attributeCondition")))
		Expect(jsonBody(requests[3])).To(Equal(settings))
	})

	It("says why an operation failed, and stops waiting with its context", func(ctx SpecContext) {
		operation := &gcp.Operation{Name: pool + "/operations/one"}
		answers["GET /v1/"+operation.Name] = `{"done":true,"error":{"code":7,"message":"not allowed"}}`
		Expect(client().Wait(ctx, operation)).To(MatchError(ContainSubstring("not allowed")))
		over, cancel := context.WithCancel(ctx)
		cancel()
		Expect(client().Wait(over, operation)).To(MatchError(context.Canceled))
		Expect(client().Wait(ctx, &gcp.Operation{Name: "../projects/p?x"})).To(MatchError(ContainSubstring("invalid operation")))
	})

	It("finds a project's number and enables services in it", func(ctx SpecContext) {
		answers["GET /v3/projects/p"] = `{"name":"projects/123","projectId":"p","state":"ACTIVE"}`
		answers["POST /v1/projects/123/services:batchEnable"] = `{"name":"operations/acf.1","done":true}`
		project, err := projects().GetProject(ctx, "p")
		Expect(err).NotTo(HaveOccurred())
		Expect(project.Number()).To(Equal("123"))
		services, err := gcp.NewServicesClient(options(api))
		Expect(err).NotTo(HaveOccurred())
		operation, err := services.Enable(ctx, project.Number(), "iam.googleapis.com", "sts.googleapis.com")
		Expect(err).NotTo(HaveOccurred())
		Expect(services.Wait(ctx, operation)).To(Succeed())
		Expect(jsonBody(api.Requests()[1])).To(Equal(map[string]any{"serviceIds": []any{"iam.googleapis.com", "sts.googleapis.com"}}))
		_, err = services.Enable(ctx, "123")
		Expect(err).To(HaveOccurred())
	})

	It("knows a conflict", func(ctx SpecContext) {
		status = http.StatusConflict
		_, err := client().CreateServiceAccount(ctx, "p", "reader", gcp.ServiceAccount{})
		Expect(gcp.IsConflict(err)).To(BeTrue())
	})

	It("asks nothing about a name that is not one", func(ctx SpecContext) {
		_, err := client().GetServiceAccount(ctx, "projects/p/serviceAccounts/x/../y")
		Expect(err).To(HaveOccurred())
		for _, build := range []func(gcp.Options) error{
			func(o gcp.Options) error { _, err := gcp.NewIAMClient(o); return err },
			func(o gcp.Options) error { _, err := gcp.NewProjectsClient(o); return err },
			func(o gcp.Options) error { _, err := gcp.NewServicesClient(o); return err },
			func(o gcp.Options) error { _, err := gcp.NewNetworksClient("p", o); return err },
			func(o gcp.Options) error { _, err := gcp.NewStorageClient(o); return err },
			func(o gcp.Options) error { _, err := gcp.NewBigQueryClient(o); return err },
			func(o gcp.Options) error { _, err := gcp.NewPubSubClient(o); return err },
		} {
			err := build(gcp.Options{Endpoint: "http://ada:secret@example.com", TokenSource: staticToken(testToken)})
			Expect(err).To(MatchError(ContainSubstring("https")))
			Expect(err.Error()).NotTo(ContainSubstring("secret"))
		}
		for _, project := range []string{"..", "a%2F..%2Fb", "."} {
			_, err = client().GetServiceAccount(ctx, "projects/"+project+"/serviceAccounts/x")
			Expect(err).To(HaveOccurred())
		}
		Expect(client().Wait(ctx, &gcp.Operation{Name: "../../operations/x"})).To(MatchError(ContainSubstring("invalid operation")))
		_, err = client().GetWorkloadIdentityPool(ctx, "telltale")
		Expect(err).To(HaveOccurred())
		_, err = client().CreateWorkloadIdentityProvider(ctx, gcp.WorkloadIdentityProvider{Name: provider})
		Expect(err).To(MatchError(ContainSubstring("google.subject")))
		_, err = projects().GetProject(ctx, "")
		Expect(err).To(HaveOccurred())
		Expect(api.Requests()).To(BeEmpty())
	})
})
