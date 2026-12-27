package azure_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/cloud/azure"
)

var _ = Describe("template deployments", func() {
	const (
		inGroup = "/subscriptions/s/resourceGroups/telltale/providers/Microsoft.Resources/deployments/vault"
		inAll   = "/subscriptions/s/providers/Microsoft.Resources/deployments/vault"
	)
	type answer struct {
		status         int
		body, location string
	}
	var (
		client     *azure.ResourceManagerClient
		server     *httptest.Server
		asked      []string
		bodies     []map[string]any
		answers    []answer
		deployment azure.Deployment
	)

	BeforeEach(func() {
		aad := newFakeAAD()
		DeferCleanup(aad.Close)
		asked, bodies = nil, nil
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			asked = append(asked, r.Method+" "+r.URL.RequestURI())
			raw, err := io.ReadAll(r.Body)
			Expect(err).NotTo(HaveOccurred())
			var body map[string]any
			if len(raw) > 0 {
				Expect(json.Unmarshal(raw, &body)).To(Succeed())
			}
			bodies = append(bodies, body)
			next := answers[0]
			if len(answers) > 1 {
				answers = answers[1:]
			}
			if next.location != "" {
				w.Header().Set("Location", next.location)
			}
			w.WriteHeader(next.status)
			_, _ = w.Write([]byte(next.body))
		}))
		DeferCleanup(server.Close)
		var err error
		client, err = azure.NewResourceManagerClient(azure.ResourceManagerOptions{SubscriptionID: "s", Credential: aad.Credential(), Endpoint: server.URL})
		Expect(err).NotTo(HaveOccurred())
		deployment = azure.Deployment{Name: "vault", ResourceGroup: "telltale", Template: json.RawMessage(`{"resources":[]}`), Parameters: map[string]any{"days": 365}}
	})

	It("deploys to a resource group, and waits for its outputs", func() {
		answers = []answer{
			{status: 201, body: `{"properties":{"provisioningState":"Accepted"}}`},
			{status: 200, body: `{"properties":{"provisioningState":"Running"}}`},
			{status: 200, body: `{"id":"` + inGroup + `","properties":{"provisioningState":"Succeeded","outputs":{"key":{"type":"String","value":"https://k"}}}}`}}
		result, err := client.Deploy(ctx(), deployment)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.ID).To(Equal(inGroup))
		Expect(result.Outputs).To(Equal(map[string]any{"key": "https://k"}))
		Expect(asked).To(Equal([]string{"PUT " + inGroup + "?api-version=2025-04-01", "GET " + inGroup + "?api-version=2025-04-01", "GET " + inGroup + "?api-version=2025-04-01"}))
		Expect(bodies[0]).To(Equal(map[string]any{"properties": map[string]any{"mode": "Incremental", "template": map[string]any{"resources": []any{}},
			"parameters": map[string]any{"days": map[string]any{"value": float64(365)}}}}))
	})

	It("deploys to the subscription, which needs a location", func() {
		deployment.ResourceGroup = ""
		answers = []answer{{status: 200, body: `{"properties":{"provisioningState":"Succeeded"}}`}}
		_, err := client.Deploy(ctx(), deployment)
		Expect(err).To(MatchError(ContainSubstring("location")))
		Expect(asked).To(BeEmpty())
		deployment.Location = "westeurope"
		_, err = client.Deploy(ctx(), deployment)
		Expect(err).NotTo(HaveOccurred())
		Expect(asked).To(Equal([]string{"PUT " + inAll + "?api-version=2025-04-01"}))
		Expect(bodies[0]).To(HaveKeyWithValue("location", "westeurope"))
	})

	It("says what failed inside a deployment", func() {
		answers = []answer{{status: 201, body: `{"properties":{"provisioningState":"Failed","error":{"code":"DeploymentFailed","message":"At least one operation failed","details":[
			{"code":"Conflict","message":"nested","details":[{"code":"VaultAlreadyExists","message":"The name is taken"}]}]}}}`}}
		_, err := client.Deploy(ctx(), deployment)
		Expect(err).To(MatchError(And(ContainSubstring("Failed"), ContainSubstring("VaultAlreadyExists: The name is taken"))))
	})

	It("says what is wrong inside a template that Azure refuses", func() {
		answers = []answer{{status: 400, body: `{"error":{"code":"InvalidTemplateDeployment","message":"m","details":[{"code":"PolicyViolation","message":"not in this region"}]}}`}}
		_, err := client.Deploy(ctx(), deployment)
		Expect(err).To(MatchError(ContainSubstring("PolicyViolation: not in this region")))
	})

	DescribeTable("refuses what is no deployment", func(change func(*azure.Deployment)) {
		change(&deployment)
		_, err := client.Deploy(ctx(), deployment)
		Expect(err).To(HaveOccurred())
		_, err = client.WhatIf(ctx(), deployment)
		Expect(err).To(HaveOccurred())
		Expect(asked).To(BeEmpty())
	},
		Entry("no name", func(d *azure.Deployment) { d.Name = "" }),
		Entry("a name that is a path", func(d *azure.Deployment) { d.Name = "../vault" }),
		Entry("Bicep that was not compiled", func(d *azure.Deployment) { d.Template = json.RawMessage(`param days int`) }),
	)

	It("shows what a deployment would change, once Azure worked it out", func() {
		answers = []answer{
			{status: 202, location: server.URL + "/subscriptions/s/operationresults/1?api-version=2020-10-01&t=x"},
			{status: 202},
			{status: 200, body: `{"status":"Succeeded","properties":{"changes":[
				{"resourceId":"/r/a","changeType":"Create","after":{}},
				{"resourceId":"/r/b","changeType":"Modify","delta":[{"path":"properties.sku","propertyChangeType":"Modify","before":"standard","after":"premium"}]},
				{"resourceId":"/r/c","changeType":"Ignore"}]}}`}}
		changes, err := client.WhatIf(ctx(), deployment)
		Expect(err).NotTo(HaveOccurred())
		Expect(changes).To(Equal([]azure.TemplateChange{
			{ResourceID: "/r/a", Type: "Create"},
			{ResourceID: "/r/b", Type: "Modify", Delta: []azure.PropertyChange{{Path: "properties.sku", Type: "Modify", Before: "standard", After: "premium"}}},
			{ResourceID: "/r/c", Type: "Ignore"}}))
		poll := "GET /subscriptions/s/operationresults/1?api-version=2020-10-01&t=x"
		Expect(asked).To(Equal([]string{"POST " + inGroup + "/whatIf?api-version=2025-04-01", poll, poll}))
	})

	It("reports a preview that failed", func() {
		answers = []answer{{status: 200, body: `{"status":"Failed","error":{"code":"InvalidTemplate","message":"m"}}`}}
		_, err := client.WhatIf(ctx(), deployment)
		Expect(err).To(MatchError(ContainSubstring("InvalidTemplate")))
	})

	It("does not take its token to another host", func() {
		var visits int
		other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { visits++ }))
		DeferCleanup(other.Close)
		for _, location := range []string{other.URL + "/result", server.URL + "@" + other.Listener.Addr().String() + "/", ""} {
			answers = []answer{{status: 202, location: location}}
			_, err := client.WhatIf(ctx(), deployment)
			Expect(err).To(HaveOccurred())
		}
		Expect(visits).To(BeZero())
	})
})

var _ = Describe("CompileBicep", func() {
	It("compiles a file with the bicep program", func(ctx context.Context) {
		if _, err := exec.LookPath("bicep"); err != nil {
			Skip("bicep is not installed")
		}
		source := filepath.Join(GinkgoT().TempDir(), "main.bicep")
		Expect(os.WriteFile(source, []byte("param days int = 1\noutput days int = days\n"), 0o600)).To(Succeed())
		template, err := azure.CompileBicep(ctx, "bicep", source)
		Expect(err).NotTo(HaveOccurred())
		var decoded struct{ Outputs map[string]any }
		Expect(json.Unmarshal(template, &decoded)).To(Succeed())
		Expect(decoded.Outputs).To(HaveKey("days"))
	})

	It("says what the program said when it fails, and refuses what is not JSON", func(ctx context.Context) {
		program := filepath.Join(GinkgoT().TempDir(), "bicep")
		write := func(script string) {
			Expect(os.WriteFile(program, []byte("#!/bin/sh\n"+script), 0o700)).To(Succeed()) //nolint:gosec // it has to run
		}
		write("echo 'main.bicep(1,1) : Error BCP018' >&2\nexit 1\n")
		_, err := azure.CompileBicep(ctx, program, "main.bicep")
		Expect(err).To(MatchError(ContainSubstring("BCP018")))
		write("echo hello\n")
		_, err = azure.CompileBicep(ctx, program, "main.bicep")
		Expect(err).To(HaveOccurred())
	})
})
