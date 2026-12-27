package aws_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
)

var _ = Describe("S3 write once, read many", func() {
	const namespace = ` xmlns="http://s3.amazonaws.com/doc/2006-03-01/"`
	var (
		client *cloudaws.S3
		seen   []recorded
		answer string
		status int
	)
	until := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	ref := cloudaws.S3ObjectRef{Bucket: "audit", Key: "2026/a.json"}

	BeforeEach(func() {
		seen, answer, status = nil, "", http.StatusOK
		session, _ := fakeAWS(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			expectSigned(r, "s3")
			body, err := io.ReadAll(r.Body)
			Expect(err).NotTo(HaveOccurred())
			if r.Method == http.MethodPut && r.Header.Get("X-Amz-Bucket-Object-Lock-Enabled") == "" {
				sum := sha256.Sum256(body)
				Expect(r.Header.Get("X-Amz-Checksum-Sha256")).To(Equal(base64.StdEncoding.EncodeToString(sum[:])))
			}
			seen = append(seen, recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: string(body)})
			w.WriteHeader(status)
			_, _ = w.Write([]byte(answer))
		})
		client = session.S3(cloudaws.S3Options{PathStyle: true})
	})
	lines := func() []string {
		var out []string
		for _, r := range seen {
			out = append(out, r.Method+" "+r.Path+"?"+r.Query+" "+r.Body)
		}
		return out
	}

	It("creates a bucket whose objects are kept", func(ctx SpecContext) {
		Expect(client.CreateBucket(ctx, "audit", cloudaws.CreateBucketOptions{ObjectLock: true})).To(Succeed())
		answer = `<ObjectLockConfiguration` + namespace + `><ObjectLockEnabled>Enabled</ObjectLockEnabled></ObjectLockConfiguration>`
		Expect(client.SetDefaultRetention(ctx, "audit", cloudaws.DefaultRetention{Mode: cloudaws.LockCompliance, Years: 7})).To(Succeed())
		Expect(client.BlockPublicAccess(ctx, "audit")).To(Succeed())
		Expect(client.EncryptWithKey(ctx, "audit", "arn:key")).To(Succeed())
		Expect(seen[0].Header.Get("X-Amz-Bucket-Object-Lock-Enabled")).To(Equal("true"))
		Expect(lines()[1:]).To(Equal([]string{
			`GET /audit?object-lock= `,
			`PUT /audit?object-lock= <ObjectLockConfiguration` + namespace + `><ObjectLockEnabled>Enabled</ObjectLockEnabled><Rule><DefaultRetention><Mode>COMPLIANCE</Mode><Years>7</Years></DefaultRetention></Rule></ObjectLockConfiguration>`,
			`PUT /audit?publicAccessBlock= <PublicAccessBlockConfiguration` + namespace + `><BlockPublicAcls>true</BlockPublicAcls><IgnorePublicAcls>true</IgnorePublicAcls><BlockPublicPolicy>true</BlockPublicPolicy><RestrictPublicBuckets>true</RestrictPublicBuckets></PublicAccessBlockConfiguration>`,
			`PUT /audit?encryption= <ServerSideEncryptionConfiguration` + namespace + `><Rule><ApplyServerSideEncryptionByDefault><SSEAlgorithm>aws:kms</SSEAlgorithm><KMSMasterKeyID>arn:key</KMSMasterKeyID></ApplyServerSideEncryptionByDefault><BucketKeyEnabled>true</BucketKeyEnabled></Rule></ServerSideEncryptionConfiguration>`,
		}))
	})

	It("does not create a bucket twice, which resets its ACL", func(ctx SpecContext) {
		tries := 0
		session, _ := fakeAWS(func(w http.ResponseWriter, _ *http.Request) {
			tries++
			w.WriteHeader(http.StatusInternalServerError)
		})
		Expect(session.S3(cloudaws.S3Options{PathStyle: true}).CreateBucket(ctx, "audit", cloudaws.CreateBucketOptions{})).NotTo(Succeed())
		Expect(tries).To(Equal(1))
	})

	It("does not turn Object Lock on, which cannot be undone", func(ctx SpecContext) {
		status, answer = http.StatusNotFound, `<Error><Code>ObjectLockConfigurationNotFoundError</Code></Error>`
		err := client.SetDefaultRetention(ctx, "audit", cloudaws.DefaultRetention{Mode: cloudaws.LockGovernance, Days: 1})
		Expect(cloudaws.IsNotFound(err)).To(BeTrue(), "%v", err)
		status, answer = http.StatusOK, `<ObjectLockConfiguration/>`
		err = client.SetDefaultRetention(ctx, "audit", cloudaws.DefaultRetention{Mode: cloudaws.LockGovernance, Days: 1})
		Expect(cloudaws.IsNotFound(err)).To(BeTrue(), "%v", err)
		Expect(lines()).To(Equal([]string{`GET /audit?object-lock= `, `GET /audit?object-lock= `}))
	})

	It("shows an event hold, and never shortens a time", func(ctx SpecContext) {
		answer = `<ObjectLockConfiguration` + namespace + `><ObjectLockEnabled>Enabled</ObjectLockEnabled><Rule><DefaultRetention><DefaultEventHold><Years>7</Years></DefaultEventHold><Mode>COMPLIANCE</Mode></DefaultRetention></Rule></ObjectLockConfiguration>`
		held := cloudaws.DefaultRetention{Mode: cloudaws.LockCompliance, EventHold: &cloudaws.EventHold{Years: 7}}
		Expect(client.GetDefaultRetention(ctx, "audit")).To(Equal(&held))
		Expect(client.SetDefaultRetention(ctx, "audit", held)).NotTo(Succeed())
		answer = `<Retention` + namespace + `><EventHold>ON</EventHold><EventHoldDuration><Years>7</Years></EventHoldDuration><Mode>COMPLIANCE</Mode><RetainUntilDate>2030-01-02T03:04:05.000Z</RetainUntilDate></Retention>`
		kept := cloudaws.Retention{Mode: cloudaws.LockCompliance, Until: until, EventHold: &cloudaws.EventHold{Years: 7}}
		Expect(client.GetRetention(ctx, ref)).To(Equal(&kept))
		Expect(client.SetRetention(ctx, ref, kept)).NotTo(Succeed())
		kept = cloudaws.Retention{Mode: cloudaws.LockCompliance, Until: until.Add(-100 * time.Millisecond)}
		Expect(client.SetRetention(ctx, ref, kept)).To(Succeed())
		Expect(seen[len(seen)-1].Body).To(ContainSubstring("2030-01-02T03:04:05Z"))
	})

	It("does not repeat what a retry could do to a newer version", func(ctx SpecContext) {
		status = http.StatusInternalServerError
		Expect(client.SetLegalHold(ctx, ref, false)).NotTo(Succeed())
		Expect(seen).To(HaveLen(1))
	})

	It("reads how long a bucket keeps its objects", func(ctx SpecContext) {
		answer = `<ObjectLockConfiguration` + namespace + `><ObjectLockEnabled>Enabled</ObjectLockEnabled><Rule><DefaultRetention><Mode>GOVERNANCE</Mode><Days>30</Days></DefaultRetention></Rule></ObjectLockConfiguration>`
		Expect(client.GetDefaultRetention(ctx, "audit")).To(Equal(&cloudaws.DefaultRetention{Mode: cloudaws.LockGovernance, Days: 30}))
		answer = `<ObjectLockConfiguration` + namespace + `><ObjectLockEnabled>Enabled</ObjectLockEnabled></ObjectLockConfiguration>`
		Expect(client.GetDefaultRetention(ctx, "audit")).To(BeNil())
		status, answer = http.StatusNotFound, `<Error><Code>ObjectLockConfigurationNotFoundError</Code></Error>`
		_, err := client.GetDefaultRetention(ctx, "audit")
		Expect(cloudaws.IsNotFound(err)).To(BeTrue(), "%v", err)
	})

	It("keeps one object, as it is written or later", func(ctx SpecContext) {
		kept := cloudaws.Retention{Mode: cloudaws.LockCompliance, Until: until.In(time.FixedZone("", 3600))}
		Expect(client.PutObject(ctx, ref, strings.NewReader("{}"), cloudaws.PutObjectOptions{IfAbsent: true, Retention: &kept, LegalHold: true})).To(Succeed())
		Expect(client.SetRetention(ctx, ref, kept)).To(Succeed())
		Expect(client.SetLegalHold(ctx, ref, true)).To(Succeed())
		Expect(client.SetLegalHold(ctx, ref, false)).To(Succeed())
		answer = `<Retention` + namespace + `><Mode>COMPLIANCE</Mode><RetainUntilDate>2030-01-02T03:04:05.000Z</RetainUntilDate></Retention>`
		Expect(client.GetRetention(ctx, ref)).To(Equal(&cloudaws.Retention{Mode: cloudaws.LockCompliance, Until: until}))

		header := seen[0].Header
		Expect(header.Get("X-Amz-Sdk-Checksum-Algorithm")).To(Equal("SHA256"))
		Expect([]string{header.Get("X-Amz-Object-Lock-Mode"), header.Get("X-Amz-Object-Lock-Retain-Until-Date"), header.Get("X-Amz-Object-Lock-Legal-Hold"), header.Get("If-None-Match")}).
			To(Equal([]string{"COMPLIANCE", "2030-01-02T03:04:05Z", "ON", "*"}))
		Expect(lines()[1:4]).To(Equal([]string{
			`PUT /audit/2026/a.json?retention= <Retention` + namespace + `><Mode>COMPLIANCE</Mode><RetainUntilDate>2030-01-02T03:04:05Z</RetainUntilDate></Retention>`,
			`PUT /audit/2026/a.json?legal-hold= <LegalHold` + namespace + `><Status>ON</Status></LegalHold>`,
			`PUT /audit/2026/a.json?legal-hold= <LegalHold` + namespace + `><Status>OFF</Status></LegalHold>`,
		}))
	})

	It("sends nothing that keeps an object for no clear time", func(ctx SpecContext) {
		for _, wrong := range []cloudaws.DefaultRetention{{Mode: cloudaws.LockCompliance}, {Mode: cloudaws.LockCompliance, Days: 1, Years: 1}, {Mode: "compliance", Days: 1}, {Mode: cloudaws.LockCompliance, Days: -1, Years: 1}} {
			Expect(client.SetDefaultRetention(ctx, "audit", wrong)).NotTo(Succeed())
		}
		for _, wrong := range []cloudaws.Retention{{Mode: cloudaws.LockCompliance}, {Until: until}} {
			Expect(client.SetRetention(ctx, ref, wrong)).NotTo(Succeed())
			Expect(client.PutObject(ctx, ref, strings.NewReader(""), cloudaws.PutObjectOptions{Retention: &wrong})).NotTo(Succeed())
		}
		Expect(seen).To(BeEmpty())
	})
})

var _ = Describe("KMS keys", func() {
	var (
		client  *cloudaws.KMS
		asked   []map[string]any
		answers map[string]string
		// failing answers this many requests with 500.
		failing int
	)

	BeforeEach(func() {
		asked, answers, failing = nil, map[string]string{}, 0
		session, _ := fakeAWS(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			expectSigned(r, "kms")
			operation := strings.TrimPrefix(r.Header.Get("X-Amz-Target"), "TrentService.")
			body := map[string]any{"operation": operation}
			Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
			asked = append(asked, body)
			if failing > 0 {
				failing--
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			answer, ok := answers[operation]
			if !ok {
				answer = `{}`
			}
			_, _ = io.WriteString(w, answer)
		})
		client = session.KMS()
	})

	It("creates a key to sign with, names it and signs", func(ctx SpecContext) {
		answers["CreateKey"] = `{"KeyMetadata":{"KeyId":"k","Arn":"arn:k","KeyState":"Enabled","KeyUsage":"SIGN_VERIFY","KeySpec":"RSA_2048"}}`
		answers["DescribeKey"] = answers["CreateKey"]
		answers["GetPublicKey"], answers["Sign"] = `{"PublicKey":"AQI="}`, `{"Signature":"AwQ="}`
		key := cloudaws.KMSKey{Usage: cloudaws.KMSSignVerify, Spec: cloudaws.KMSRSA2048}
		policy := cloudaws.PolicyDocument{Version: cloudaws.PolicyVersion, Statement: []cloudaws.PolicyStatement{{Effect: "Allow", Principal: cloudaws.Principals{"AWS": {"arn:root"}}, Action: []string{"kms:*"}, Resource: []string{"*"}}}}
		made, err := client.CreateKey(ctx, key, cloudaws.CreateKeyOptions{Policy: &policy, Tags: cloudaws.Tags{{Key: "app", Value: "telltale"}}})
		Expect(err).NotTo(HaveOccurred())
		key.ID, key.ARN, key.State = "k", "arn:k", "Enabled"
		Expect(*made).To(Equal(key))
		Expect(client.CreateAlias(ctx, "alias/telltale", "k")).To(Succeed())
		Expect(client.DescribeKey(ctx, "alias/telltale")).To(Equal(&key))
		Expect(client.GetPublicKey(ctx, "k")).To(Equal([]byte{1, 2}))
		Expect(client.Sign(ctx, cloudaws.KMSSignInput{KeyID: "k", Digest: []byte{5}, Algorithm: cloudaws.KMSSignRS256})).To(Equal([]byte{3, 4}))
		Expect(asked).To(Equal([]map[string]any{
			{"operation": "CreateKey", "KeyUsage": "SIGN_VERIFY", "KeySpec": "RSA_2048", "Tags": []any{map[string]any{"TagKey": "app", "TagValue": "telltale"}},
				"Policy": `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":["arn:root"]},"Action":["kms:*"],"Resource":["*"]}]}`},
			{"operation": "CreateAlias", "AliasName": "alias/telltale", "TargetKeyId": "k"},
			{"operation": "DescribeKey", "KeyId": "alias/telltale"},
			{"operation": "GetPublicKey", "KeyId": "k"},
			{"operation": "Sign", "KeyId": "k", "Message": "BQ==", "MessageType": "DIGEST", "SigningAlgorithm": "RSASSA_PKCS1_V1_5_SHA_256"},
		}))
	})

	It("rotates a key and deletes one with a delay", func(ctx SpecContext) {
		Expect(client.EnableKeyRotation(ctx, "k")).To(Succeed())
		Expect(client.ScheduleKeyDeletion(ctx, "k", 30)).To(Succeed())
		Expect(asked).To(Equal([]map[string]any{{"operation": "EnableKeyRotation", "KeyId": "k"}, {"operation": "ScheduleKeyDeletion", "KeyId": "k", "PendingWindowInDays": 30.0}}))
		Expect(client.ScheduleKeyDeletion(ctx, "k", 0)).NotTo(Succeed())
		Expect(client.CreateAlias(ctx, "telltale", "k")).NotTo(Succeed())
		_, err := client.Sign(ctx, cloudaws.KMSSignInput{KeyID: "k"})
		Expect(err).To(HaveOccurred())
		Expect(asked).To(HaveLen(2))
	})

	It("does not create a second key when it cannot tell about the first", func(ctx SpecContext) {
		failing = 1
		_, err := client.CreateKey(ctx, cloudaws.KMSKey{}, cloudaws.CreateKeyOptions{})
		Expect(err).To(HaveOccurred())
		Expect(asked).To(HaveLen(1))
	})
})
