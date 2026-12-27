package aws_test

import (
	"context"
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

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
)

var _ = Describe("Metadata", func() {
	const (
		document = `{"accountId":"123456789012","region":"eu-west-2","availabilityZone":"eu-west-2a","instanceId":"i-1","instanceType":"m7g.large","imageId":"ami-1","privateIp":"10.0.1.5"}`
		macs     = "/latest/meta-data/network/interfaces/macs/0a:00:00:00:00:01/"
	)
	var (
		metadata *cloudaws.Metadata
		tokens   int
		// refused is a session token that the service no longer takes.
		refused string
		answers map[string]string
	)

	BeforeEach(func() {
		tokens, refused = 0, ""
		answers = map[string]string{
			"/latest/dynamic/instance-identity/document": document, "/latest/dynamic/instance-identity/rsa2048": "MIAG",
			"/latest/meta-data/mac": "0a:00:00:00:00:01", macs + "vpc-id": "vpc-1", macs + "vpc-ipv4-cidr-blocks": "10.0.0.0/16\n10.1.0.0/16",
			macs + "subnet-id": "subnet-1", macs + "subnet-ipv4-cidr-block": "10.0.1.0/24", macs + "security-group-ids": "sg-1\nsg-2", macs + "local-ipv4s": "10.0.1.5",
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			if r.Method == http.MethodPut {
				Expect(r.URL.Path).To(Equal("/latest/api/token"))
				Expect(r.Header.Get("X-aws-ec2-metadata-token-ttl-seconds")).To(Equal("21600"))
				tokens++
				_, _ = w.Write([]byte{'t', byte('0' + tokens)})
				return
			}
			if token := r.Header.Get("X-aws-ec2-metadata-token"); token == "" || token == refused {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			answer, ok := answers[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(answer))
		}))
		DeferCleanup(server.Close)
		var err error
		metadata, err = cloudaws.NewMetadata(server.URL + "/")
		Expect(err).NotTo(HaveOccurred())
	})

	It("says what the instance is, and proves it", func(ctx SpecContext) {
		Expect(metadata.Instance(ctx)).To(Equal(&cloudaws.Instance{AccountID: "123456789012", Region: "eu-west-2", AvailabilityZone: "eu-west-2a",
			InstanceID: "i-1", InstanceType: "m7g.large", ImageID: "ami-1", PrivateIP: "10.0.1.5"}))
		Expect(metadata.InstanceProof(ctx)).To(Equal(&cloudaws.InstanceProof{Document: document, PKCS7: "MIAG"}))
		Expect(tokens).To(Equal(1))
	})

	It("says where the instance is, with or without a public address", func(ctx SpecContext) {
		network := cloudaws.Network{VPCID: "vpc-1", VPCCIDRs: []string{"10.0.0.0/16", "10.1.0.0/16"}, SubnetID: "subnet-1", SubnetCIDR: "10.0.1.0/24",
			SecurityGroupIDs: []string{"sg-1", "sg-2"}, PrivateIPs: []string{"10.0.1.5"}, PublicIPs: []string{}, VPCIPv6CIDRs: []string{}, SubnetIPv6CIDRs: []string{}, IPv6s: []string{}}
		Expect(metadata.Network(ctx)).To(Equal(&network))
		answers[macs+"public-ipv4s"], network.PublicIPs = "203.0.113.7", []string{"203.0.113.7"}
		Expect(metadata.Network(ctx)).To(Equal(&network))
		delete(answers, macs+"subnet-id")
		_, err := metadata.Network(ctx)
		Expect(cloudaws.IsNotFound(err)).To(BeTrue(), "%v", err)
	})

	It("says where an instance with only IPv6 addresses is", func(ctx SpecContext) {
		for _, name := range []string{"vpc-ipv4-cidr-blocks", "subnet-ipv4-cidr-block", "local-ipv4s"} {
			delete(answers, macs+name)
		}
		answers[macs+"vpc-ipv6-cidr-blocks"], answers[macs+"subnet-ipv6-cidr-blocks"], answers[macs+"ipv6s"] = "2001:db8::/56", "2001:db8::/64", "2001:db8::5"
		Expect(metadata.Network(ctx)).To(Equal(&cloudaws.Network{VPCID: "vpc-1", VPCCIDRs: []string{}, VPCIPv6CIDRs: []string{"2001:db8::/56"}, SubnetID: "subnet-1",
			SubnetIPv6CIDRs: []string{"2001:db8::/64"}, SecurityGroupIDs: []string{"sg-1", "sg-2"}, PrivateIPs: []string{}, PublicIPs: []string{}, IPv6s: []string{"2001:db8::5"}}))
	})

	It("gets a new session once when its own is refused", func(ctx SpecContext) {
		Expect(metadata.Instance(ctx)).NotTo(BeNil())
		refused = "t1"
		Expect(metadata.Instance(ctx)).NotTo(BeNil())
		Expect(tokens).To(Equal(2))
	})

	It("does not fall back to IMDSv1", func(ctx SpecContext) {
		var methods []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			methods = append(methods, r.Method)
			if r.Method == http.MethodPut {
				w.WriteHeader(http.StatusForbidden)
			}
		}))
		DeferCleanup(server.Close)
		old, err := cloudaws.NewMetadata(server.URL)
		Expect(err).NotTo(HaveOccurred())
		_, err = old.Get(ctx, "/latest/meta-data/instance-id")
		Expect(err).To(MatchError(ContainSubstring("session token")))
		Expect(methods).To(Equal([]string{"PUT"}))
	})

	It("keeps its session to itself", func(ctx SpecContext) {
		elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { Fail("asked another host") }))
		DeferCleanup(elsewhere.Close)
		_, err := metadata.Get(ctx, "@"+strings.TrimPrefix(elsewhere.URL, "http://")+"/latest/meta-data/mac")
		Expect(err).To(MatchError(ContainSubstring("start with /")))
		redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut {
				_, _ = w.Write([]byte("t"))
				return
			}
			http.Redirect(w, r, elsewhere.URL, http.StatusFound)
		}))
		DeferCleanup(redirecting.Close)
		other, err := cloudaws.NewMetadata(redirecting.URL)
		Expect(err).NotTo(HaveOccurred())
		_, err = other.Get(ctx, "/latest/meta-data/mac")
		Expect(err).To(MatchError(ContainSubstring("302")))
	})

	It("can be turned off", func(ctx SpecContext) {
		GinkgoT().Setenv("AWS_EC2_METADATA_DISABLED", "true")
		_, err := metadata.Instance(ctx)
		Expect(err).To(MatchError(ContainSubstring("AWS_EC2_METADATA_DISABLED")))
	})
})

var _ = Describe("Principals", func() {
	DescribeTable("are read from the caller's ARN", func(arn string, want cloudaws.Principal) {
		Expect(cloudaws.CallerIdentity{ARN: arn}.Principal()).To(Equal(want))
	},
		Entry("root", "arn:aws:iam::123456789012:root", cloudaws.Principal{Kind: cloudaws.PrincipalRoot}),
		Entry("user", "arn:aws:iam::123456789012:user/ada", cloudaws.Principal{Kind: cloudaws.PrincipalUser, Name: "ada"}),
		Entry("user in a path", "arn:aws:iam::123456789012:user/eng/uk/ada", cloudaws.Principal{Kind: cloudaws.PrincipalUser, Name: "ada"}),
		Entry("role", "arn:aws-cn:sts::123456789012:assumed-role/admin/ada@example.com", cloudaws.Principal{Kind: cloudaws.PrincipalAssumedRole, Name: "admin", Session: "ada@example.com"}),
		Entry("federated", "arn:aws:sts::123456789012:federated-user/ada", cloudaws.Principal{Kind: cloudaws.PrincipalFederatedUser, Name: "ada"}),
	)

	DescribeTable("are nobody otherwise", func(arn string) {
		_, err := cloudaws.CallerIdentity{ARN: arn}.Principal()
		Expect(err).To(HaveOccurred())
	},
		Entry("empty", ""),
		Entry("another service", "arn:aws:s3:::user/ada"),
		Entry("no name", "arn:aws:iam::123456789012:user/"),
		Entry("a role without a session", "arn:aws:sts::123456789012:assumed-role/admin"),
		Entry("a role with an empty session", "arn:aws:sts::123456789012:assumed-role/admin/"),
		Entry("a role with a slash in the session", "arn:aws:sts::123456789012:assumed-role/admin/a/b"),
		Entry("more than root", "arn:aws:iam::123456789012:root/anything"),
		Entry("root of the wrong service", "arn:aws:sts::123456789012:root"),
		Entry("a new kind", "arn:aws:iam::123456789012:robot/ada"),
	)
})

var _ = Describe("Web identity", func() {
	const role = "arn:aws:iam::123456789012:role/admin"

	It("trades a token for a role's credentials, unsigned, and keeps them", func(ctx SpecContext) {
		expires := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
		var asked []url.Values
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			Expect(r.Header).NotTo(HaveKey("Authorization"))
			asked = append(asked, readForm(r))
			_, _ = io.WriteString(w, `<R><AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>A</AccessKeyId><SecretAccessKey>S</SecretAccessKey><SessionToken>T</SessionToken><Expiration>`+
				expires.Format(time.RFC3339)+`</Expiration></Credentials></AssumeRoleWithWebIdentityResult></R>`)
		}))
		DeferCleanup(server.Close)
		provider, err := cloudaws.NewWebIdentityProvider(cloudaws.WebIdentityOptions{Region: testRegion, RoleARN: role, SessionName: "ada", Duration: 30 * time.Minute, Endpoint: server.URL,
			Token: func(context.Context) (string, error) { return "the.jwt", nil }})
		Expect(err).NotTo(HaveOccurred())
		for range 2 {
			got, err := provider.Retrieve(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect([]string{got.AccessKeyID, got.SecretAccessKey, got.SessionToken}).To(Equal([]string{"A", "S", "T"}))
			Expect(got.Expires).To(BeTemporally("==", expires))
		}
		Expect(asked).To(Equal([]url.Values{{"Action": {"AssumeRoleWithWebIdentity"}, "Version": {"2011-06-15"}, "RoleArn": {role}, "RoleSessionName": {"ada"},
			"WebIdentityToken": {"the.jwt"}, "DurationSeconds": {"1800"}}}))
	})

	It("says when there is no token, or the role does not trust it", func(ctx SpecContext) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<ErrorResponse><Error><Code>AccessDenied</Code><Message>no</Message></Error></ErrorResponse>`)
		}))
		DeferCleanup(server.Close)
		var failure error
		options := cloudaws.WebIdentityOptions{Region: testRegion, RoleARN: role, SessionName: "ada", Endpoint: server.URL, Token: func(context.Context) (string, error) { return "the.jwt", failure }}
		provider, err := cloudaws.NewWebIdentityProvider(options)
		Expect(err).NotTo(HaveOccurred())
		_, err = provider.Retrieve(ctx)
		Expect(err).To(MatchError(ContainSubstring("AccessDenied")))
		Expect(err.Error()).NotTo(ContainSubstring("the.jwt"))
		failure = errors.New("no broker")
		_, err = provider.Retrieve(ctx)
		Expect(err).To(MatchError(failure))
		for _, spoil := range []func(*cloudaws.WebIdentityOptions){
			func(o *cloudaws.WebIdentityOptions) { o.Token = nil },
			func(o *cloudaws.WebIdentityOptions) { o.Region = "example.com/" },
			func(o *cloudaws.WebIdentityOptions) { o.Endpoint = "http://sts.example.com" },
		} {
			wrong := options
			spoil(&wrong)
			_, err = cloudaws.NewWebIdentityProvider(wrong)
			Expect(err).To(HaveOccurred())
		}
	})

	It("takes the token nowhere else, and no credentials that never end", func(ctx SpecContext) {
		elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { Fail("sent the token on") }))
		DeferCleanup(elsewhere.Close)
		redirect := true
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if redirect {
				http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
				return
			}
			_, _ = io.WriteString(w, `<R><AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>A</AccessKeyId><SecretAccessKey>S</SecretAccessKey><SessionToken>T</SessionToken></Credentials></AssumeRoleWithWebIdentityResult></R>`)
		}))
		DeferCleanup(server.Close)
		provider, err := cloudaws.NewWebIdentityProvider(cloudaws.WebIdentityOptions{Region: testRegion, RoleARN: role, SessionName: "ada", Endpoint: server.URL, Token: func(context.Context) (string, error) { return "the.jwt", nil }})
		Expect(err).NotTo(HaveOccurred())
		_, err = provider.Retrieve(ctx)
		Expect(err).To(MatchError(ContainSubstring("307")))
		redirect = false
		_, err = provider.Retrieve(ctx)
		Expect(err).To(MatchError(ContainSubstring("expire")))
	})
})

var _ = Describe("Pod identity", func() {
	It("gives a service account a role, finds it and takes it back", func(ctx SpecContext) {
		var seen []recorded
		session, _ := fakeAWS(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			expectSigned(r, "eks")
			body, err := io.ReadAll(r.Body)
			Expect(err).NotTo(HaveOccurred())
			seen = append(seen, recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(body)})
			switch {
			case r.Method == http.MethodPost:
				_, _ = io.WriteString(w, `{"association":{"associationId":"a-1","namespace":"access","serviceAccount":"broker","roleArn":"arn:r"}}`)
			case r.URL.Query().Get("serviceAccount") == "broker":
				_, _ = io.WriteString(w, `{"associations":[{"associationId":"a-1","namespace":"access","serviceAccount":"broker"}]}`)
			default:
				_, _ = io.WriteString(w, `{"associations":[]}`)
			}
		})
		eks, want := session.EKS(), cloudaws.PodIdentity{Namespace: "access", ServiceAccount: "broker", RoleARN: "arn:r"}
		made, err := eks.CreatePodIdentity(ctx, "prod", want)
		Expect(err).NotTo(HaveOccurred())
		want.ID = "a-1"
		Expect(*made).To(Equal(want))
		want.RoleARN = ""
		Expect(eks.FindPodIdentity(ctx, "prod", "access", "broker")).To(Equal(&want))
		Expect(eks.FindPodIdentity(ctx, "prod", "access", "other")).To(BeNil())
		Expect(eks.DeletePodIdentity(ctx, "prod", "a-1")).To(Succeed())
		_, err = eks.CreatePodIdentity(ctx, "prod", cloudaws.PodIdentity{Namespace: "access", ServiceAccount: "broker"})
		Expect(err).To(HaveOccurred())

		for _, id := range []string{"", "a/../../other", ".."} {
			Expect(eks.DeletePodIdentity(ctx, "prod", id)).NotTo(Succeed())
			Expect(eks.DeletePodIdentity(ctx, id, "a-1")).NotTo(Succeed())
		}

		var sent map[string]string
		Expect(json.Unmarshal([]byte(seen[0].Body), &sent)).To(Succeed())
		Expect(sent["clientRequestToken"]).To(HaveLen(36))
		delete(sent, "clientRequestToken")
		Expect(sent).To(Equal(map[string]string{"namespace": "access", "serviceAccount": "broker", "roleArn": "arn:r"}))
		seen[0].Body = ""
		const path = "/clusters/prod/pod-identity-associations"
		Expect(seen).To(Equal([]recorded{
			{Method: "POST", Path: path},
			{Method: "GET", Path: path, Query: "namespace=access&serviceAccount=broker"},
			{Method: "GET", Path: path, Query: "namespace=access&serviceAccount=other"},
			{Method: "DELETE", Path: path + "/a-1"},
		}))
	})
})
