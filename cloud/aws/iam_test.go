package aws_test

import (
	"net/http"
	"net/url"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
)

var _ = Describe("IAM", func() {
	const (
		provider = "arn:aws:iam::123456789012:oidc-provider/broker.example.com"
		role     = "arn:aws:iam::123456789012:role/staging-admin"
	)
	trust := cloudaws.PolicyDocument{Version: cloudaws.PolicyVersion, Statement: []cloudaws.PolicyStatement{{
		Effect: "Allow", Principal: cloudaws.Principals{"Federated": {provider}}, Action: []string{"sts:AssumeRoleWithWebIdentity"},
		Condition: map[string]map[string][]string{"StringEquals": {"broker.example.com:aud": {"sts.amazonaws.com"}}},
	}}}
	const trustJSON = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"Federated":["` + provider + `"]},"Action":["sts:AssumeRoleWithWebIdentity"],"Condition":{"StringEquals":{"broker.example.com:aud":["sts.amazonaws.com"]}}}]}`

	// iam answers each operation with body, and records what it was asked.
	iam := func(answers map[string]string) (*cloudaws.IAM, *[]url.Values) {
		asked := &[]url.Values{}
		session, _ := fakeAWS(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			Expect(r.Header.Get("Authorization")).To(ContainSubstring("/us-east-1/iam/aws4_request"))
			form := readForm(r)
			Expect(form.Get("Version")).To(Equal("2010-05-08"))
			*asked = append(*asked, form)
			_, _ = w.Write([]byte(answers[form.Get("Action")]))
		})
		return session.IAM(), asked
	}

	It("trusts an OIDC issuer", func(ctx SpecContext) {
		client, asked := iam(map[string]string{
			"CreateOpenIDConnectProvider": `<R><CreateOpenIDConnectProviderResult><OpenIDConnectProviderArn>` + provider + `</OpenIDConnectProviderArn></CreateOpenIDConnectProviderResult></R>`,
			"GetOpenIDConnectProvider":    `<R><GetOpenIDConnectProviderResult><Url>broker.example.com</Url><ClientIDList><member>a</member><member>b</member></ClientIDList></GetOpenIDConnectProviderResult></R>`,
		})
		arn, err := client.CreateOIDCProvider(ctx, cloudaws.OIDCProvider{URL: "https://broker.example.com", ClientIDs: []string{"a", "b"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(arn).To(Equal(provider))
		Expect((*asked)[0]).To(Equal(url.Values{"Action": {"CreateOpenIDConnectProvider"}, "Version": {"2010-05-08"},
			"Url": {"https://broker.example.com"}, "ClientIDList.member.1": {"a"}, "ClientIDList.member.2": {"b"}}))
		Expect(client.GetOIDCProvider(ctx, arn)).To(Equal(&cloudaws.OIDCProvider{URL: "broker.example.com", ClientIDs: []string{"a", "b"}}))
	})

	It("does not trust an issuer without an audience or https", func(ctx SpecContext) {
		client, asked := iam(nil)
		for _, wrong := range []cloudaws.OIDCProvider{{URL: "https://broker.example.com"}, {URL: "http://broker.example.com", ClientIDs: []string{"a"}}} {
			_, err := client.CreateOIDCProvider(ctx, wrong)
			Expect(err).To(HaveOccurred())
		}
		Expect(*asked).To(BeEmpty())
	})

	It("creates a role and reads back who it trusts", func(ctx SpecContext) {
		client, asked := iam(map[string]string{
			"CreateRole": `<R><CreateRoleResult><Role><Arn>` + role + `</Arn></Role></CreateRoleResult></R>`,
			"GetRole": `<R><GetRoleResult><Role><RoleName>staging-admin</RoleName><Arn>` + role + `</Arn><MaxSessionDuration>7200</MaxSessionDuration><AssumeRolePolicyDocument>` +
				strings.ReplaceAll(url.QueryEscape(trustJSON), "+", "%20") + `</AssumeRolePolicyDocument></Role></GetRoleResult></R>`,
		})
		Expect(client.CreateRole(ctx, cloudaws.Role{Name: "staging-admin", Description: "Staging", Trust: trust, MaxSessionSeconds: 7200})).To(Equal(role))
		Expect((*asked)[0]).To(Equal(url.Values{"Action": {"CreateRole"}, "Version": {"2010-05-08"}, "RoleName": {"staging-admin"},
			"Description": {"Staging"}, "MaxSessionDuration": {"7200"}, "AssumeRolePolicyDocument": {trustJSON}}))
		Expect(client.GetRole(ctx, "staging-admin")).To(Equal(&cloudaws.Role{Name: "staging-admin", ARN: role, Trust: trust, MaxSessionSeconds: 7200}))
	})

	It("gives and takes what a role may do", func(ctx SpecContext) {
		client, asked := iam(nil)
		permissions := cloudaws.PolicyDocument{Version: cloudaws.PolicyVersion, Statement: []cloudaws.PolicyStatement{{Effect: "Allow", Action: []string{"s3:GetObject"}, Resource: []string{"*"}}}}
		Expect(client.SetRoleTrust(ctx, "r", trust)).To(Succeed())
		Expect(client.PutRolePolicy(ctx, "r", "p", permissions)).To(Succeed())
		Expect(client.AttachRolePolicy(ctx, "r", "arn:p")).To(Succeed())
		Expect(client.DeleteRolePolicy(ctx, "r", "p")).To(Succeed())
		Expect(client.DetachRolePolicy(ctx, "r", "arn:p")).To(Succeed())
		Expect(client.DeleteRole(ctx, "r")).To(Succeed())
		Expect(client.AddOIDCProviderClientID(ctx, provider, "c")).To(Succeed())
		Expect(client.DeleteOIDCProvider(ctx, provider)).To(Succeed())
		version := []string{"2010-05-08"}
		Expect(*asked).To(Equal([]url.Values{
			{"Action": {"UpdateAssumeRolePolicy"}, "Version": version, "RoleName": {"r"}, "PolicyDocument": {trustJSON}},
			{"Action": {"PutRolePolicy"}, "Version": version, "RoleName": {"r"}, "PolicyName": {"p"},
				"PolicyDocument": {`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject"],"Resource":["*"]}]}`}},
			{"Action": {"AttachRolePolicy"}, "Version": version, "RoleName": {"r"}, "PolicyArn": {"arn:p"}},
			{"Action": {"DeleteRolePolicy"}, "Version": version, "RoleName": {"r"}, "PolicyName": {"p"}},
			{"Action": {"DetachRolePolicy"}, "Version": version, "RoleName": {"r"}, "PolicyArn": {"arn:p"}},
			{"Action": {"DeleteRole"}, "Version": version, "RoleName": {"r"}},
			{"Action": {"AddClientIDToOpenIDConnectProvider"}, "Version": version, "OpenIDConnectProviderArn": {provider}, "ClientID": {"c"}},
			{"Action": {"DeleteOpenIDConnectProvider"}, "Version": version, "OpenIDConnectProviderArn": {provider}},
		}))
	})

	DescribeTable("tells what is there from what is not", func(ctx SpecContext, status int, code string, missing, exists bool) {
		session, _ := fakeAWS(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`<ErrorResponse><Error><Code>` + code + `</Code><Message>m</Message></Error></ErrorResponse>`))
		})
		_, err := session.IAM().GetRole(ctx, "r")
		Expect([]bool{cloudaws.IsNotFound(err), cloudaws.IsAlreadyExists(err)}).To(Equal([]bool{missing, exists}))
	},
		Entry("missing", http.StatusNotFound, "NoSuchEntity", true, false),
		Entry("there", http.StatusConflict, "EntityAlreadyExists", false, true),
		Entry("hidden", http.StatusForbidden, "AccessDenied", false, false),
	)
})
