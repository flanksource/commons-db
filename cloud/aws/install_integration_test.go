package aws_test

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"fmt"
	"io"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
	"github.com/flanksource/commons-db/cloud/aws/awstest"
)

// These specs install, read back and remove what a service needs, in the ministack
// emulator. It enforces no permissions, so they do not show that AWS allows it.
var _ = Describe("installing on ministack", Label("integration"), Ordered, ContinueOnFailure, func() {
	var (
		emulator *awstest.Emulator
		session  *cloudaws.Session
		name     = fmt.Sprintf("install-%d", time.Now().UnixNano())
		tags     = cloudaws.Tags{{Key: "Name", Value: name}}
		mine     = cloudaws.Filters{"tag:Name": {name}}
	)

	BeforeAll(func(ctx SpecContext) {
		var err error
		emulator, err = awstest.Start(ctx)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(ctx SpecContext) { Expect(emulator.Stop(ctx)).To(Succeed()) }, NodeTimeout(2*time.Minute))
		session, err = cloudaws.NewSession(emulator.SessionOptions())
		Expect(err).NotTo(HaveOccurred())
	}, NodeTimeout(10*time.Minute))

	It("knows who calls", func(ctx SpecContext) {
		caller, err := session.STS().GetCallerIdentity(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = caller.Principal()
		Expect(err).NotTo(HaveOccurred())
	})

	It("trades a web identity token for credentials that work", func(ctx SpecContext) {
		role, err := session.IAM().CreateRole(ctx, cloudaws.Role{Name: name, Trust: cloudaws.PolicyDocument{Version: cloudaws.PolicyVersion, Statement: []cloudaws.PolicyStatement{{
			Effect: "Allow", Principal: cloudaws.Principals{"Federated": {"broker.example.com"}}, Action: []string{"sts:AssumeRoleWithWebIdentity"}}}}})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(ctx SpecContext) { Expect(session.IAM().DeleteRole(ctx, name)).To(Succeed()) })
		provider, err := cloudaws.NewWebIdentityProvider(cloudaws.WebIdentityOptions{Region: emulator.Region, RoleARN: role, SessionName: "ada", Endpoint: emulator.Endpoint,
			Token: func(context.Context) (string, error) { return "e30.e30.c2ln", nil }})
		Expect(err).NotTo(HaveOccurred())
		credentials, err := provider.Retrieve(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(credentials.Expires).To(BeTemporally(">", time.Now()))

		options := emulator.SessionOptions()
		options.Credentials = provider
		assumed, err := cloudaws.NewSession(options)
		Expect(err).NotTo(HaveOccurred())
		_, err = assumed.STS().GetCallerIdentity(ctx)
		Expect(err).NotTo(HaveOccurred())
	})

	It("creates a network, finds it by its tags and removes it", func(ctx SpecContext) {
		ec2 := session.EC2()
		vpc, err := ec2.CreateVPC(ctx, cloudaws.VPC{CIDR: "10.42.0.0/16", Tags: tags})
		Expect(err).NotTo(HaveOccurred())
		Expect(ec2.EnableDNS(ctx, vpc.ID)).To(Succeed())
		subnet, err := ec2.CreateSubnet(ctx, cloudaws.Subnet{VPCID: vpc.ID, CIDR: "10.42.1.0/24", Tags: tags})
		Expect(err).NotTo(HaveOccurred())
		Expect(subnet.VPCID).To(Equal(vpc.ID))

		vpcs, err := ec2.DescribeVPCs(ctx, mine)
		Expect(err).NotTo(HaveOccurred())
		Expect(vpcs).To(HaveExactElements(And(HaveField("ID", vpc.ID), HaveField("CIDR", "10.42.0.0/16"), HaveField("Tags", tags))))
		subnets, err := ec2.DescribeSubnets(ctx, cloudaws.Filters{"vpc-id": {vpc.ID}})
		Expect(err).NotTo(HaveOccurred())
		Expect(subnets).To(ContainElement(And(HaveField("ID", subnet.ID), HaveField("CIDR", "10.42.1.0/24"))))

		group := cloudaws.SecurityGroup{Name: name, Description: "Broker", VPCID: vpc.ID}
		groupID, err := ec2.CreateSecurityGroup(ctx, group)
		Expect(err).NotTo(HaveOccurred())
		_, err = ec2.CreateSecurityGroup(ctx, group)
		Expect(cloudaws.IsAlreadyExists(err)).To(BeTrue(), "%v", err)
		https := cloudaws.Rule{Protocol: "tcp", FromPort: 443, ToPort: 443, CIDRs: []string{"10.42.0.0/16"}, Description: "HTTPS"}
		Expect(ec2.AllowRule(ctx, groupID, cloudaws.Ingress, https)).To(Succeed())
		Expect(ec2.RevokeRule(ctx, groupID, cloudaws.Ingress, https)).To(Succeed())
		groups, err := ec2.DescribeSecurityGroups(ctx, cloudaws.Filters{"vpc-id": {vpc.ID}, "group-name": {name}})
		Expect(err).NotTo(HaveOccurred())
		Expect(groups).To(HaveExactElements(And(HaveField("ID", groupID), HaveField("Name", name), HaveField("VPCID", vpc.ID))))

		endpoint, err := ec2.CreateVPCEndpoint(ctx, cloudaws.VPCEndpoint{VPCID: vpc.ID, ServiceName: "com.amazonaws." + emulator.Region + ".kms",
			SubnetIDs: []string{subnet.ID}, SecurityGroupIDs: []string{groupID}, PrivateDNS: true})
		Expect(err).NotTo(HaveOccurred())
		endpoints, err := ec2.DescribeVPCEndpoints(ctx, cloudaws.Filters{"vpc-id": {vpc.ID}})
		Expect(err).NotTo(HaveOccurred())
		Expect(endpoints).To(ContainElement(And(HaveField("ID", endpoint.ID), HaveField("VPCID", vpc.ID))))

		Expect(ec2.DeleteVPCEndpoint(ctx, endpoint.ID)).To(Succeed())
		Expect(ec2.DeleteSecurityGroup(ctx, groupID)).To(Succeed())
		Expect(ec2.DeleteSubnet(ctx, subnet.ID)).To(Succeed())
		Expect(ec2.DeleteVPC(ctx, vpc.ID)).To(Succeed())
		Expect(ec2.DescribeVPCs(ctx, mine)).To(BeEmpty())
		Expect(cloudaws.IsNotFound(ec2.DeleteVPC(ctx, vpc.ID))).To(BeTrue())
	})

	It("makes a stack from a template, changes it, and removes it", func(ctx SpecContext) {
		stacks := session.CloudFormation()
		template := cloudaws.StackTemplate{Name: name, Capabilities: []string{cloudaws.CapabilityIAM}, Parameters: map[string]string{"Days": "1"}, Tags: tags, Body: `
Parameters: {Days: {Type: Number}}
Resources:
  Key:
    Type: AWS::KMS::Key
    Properties: {KeySpec: ECC_NIST_P256, KeyUsage: KEY_AGREEMENT, KeyPolicy: {Version: "2012-10-17", Statement: [{Effect: Allow, Principal: {AWS: !Sub "arn:aws:iam::${AWS::AccountId}:root"}, Action: "kms:*", Resource: "*"}]}}
Outputs:
  Key: {Value: !GetAtt Key.Arn}
  Days: {Value: !Ref Days}
`}
		discarded, err := stacks.Plan(ctx, template)
		Expect(err).NotTo(HaveOccurred())
		Expect(discarded.New).To(BeTrue())
		Expect(discarded.Changes).To(HaveExactElements(And(HaveField("Action", "Add"), HaveField("LogicalID", "Key"), HaveField("Type", "AWS::KMS::Key"))))
		Expect(stacks.Discard(ctx, discarded)).To(Succeed())
		_, err = stacks.GetStack(ctx, name)
		Expect(cloudaws.IsNotFound(err)).To(BeTrue(), "%v", err)

		plan, err := stacks.Plan(ctx, template)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(ctx SpecContext) { Expect(stacks.DeleteStack(ctx, name)).To(Succeed()) }, NodeTimeout(time.Minute))
		made, err := stacks.Apply(ctx, plan)
		Expect(err).NotTo(HaveOccurred())
		Expect(made.Outputs).To(HaveKeyWithValue("Days", "1"))
		key, err := session.KMS().DescribeKey(ctx, made.Outputs["Key"])
		Expect(err).NotTo(HaveOccurred())
		Expect(key.Usage).To(Equal("KEY_AGREEMENT"))

		same, err := stacks.Plan(ctx, template)
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{same.ChangeSetID, same.Changes}).To(Equal([]any{"", []cloudaws.StackChange(nil)}))

		broken := template
		broken.Body = strings.Replace(template.Body, "Outputs:", "  Bad: {Type: \"AWS::KMS::Alias\", Properties: {AliasName: not-an-alias, TargetKeyId: !Ref Key}}\nOutputs:", 1)
		if plan, err = stacks.Plan(ctx, broken); err == nil {
			_, err = stacks.Apply(ctx, plan)
		}
		Expect(err).To(HaveOccurred())
		GinkgoWriter.Println(err)
	}, NodeTimeout(2*time.Minute))

	It("signs with a key that never leaves KMS", func(ctx SpecContext) {
		kms, alias := session.KMS(), "alias/"+name
		key, err := kms.CreateKey(ctx, cloudaws.KMSKey{Description: "Broker", Usage: cloudaws.KMSSignVerify, Spec: cloudaws.KMSRSA2048}, cloudaws.CreateKeyOptions{Tags: tags})
		Expect(err).NotTo(HaveOccurred())
		Expect(kms.CreateAlias(ctx, alias, key.ID)).To(Succeed())
		Expect(cloudaws.IsAlreadyExists(kms.CreateAlias(ctx, alias, key.ID))).To(BeTrue())
		found, err := kms.DescribeKey(ctx, alias)
		Expect(err).NotTo(HaveOccurred())
		Expect([]string{found.ARN, found.Usage, found.Spec}).To(Equal([]string{key.ARN, cloudaws.KMSSignVerify, cloudaws.KMSRSA2048}))

		der, err := kms.GetPublicKey(ctx, alias)
		Expect(err).NotTo(HaveOccurred())
		public, err := x509.ParsePKIXPublicKey(der)
		Expect(err).NotTo(HaveOccurred())
		digest := sha256.Sum256([]byte("header.claims"))
		signature, err := kms.Sign(ctx, cloudaws.KMSSignInput{KeyID: alias, Digest: digest[:], Algorithm: cloudaws.KMSSignRS256})
		Expect(err).NotTo(HaveOccurred())
		Expect(rsa.VerifyPKCS1v15(public.(*rsa.PublicKey), crypto.SHA256, digest[:], signature)).To(Succeed())
		Expect(kms.ScheduleKeyDeletion(ctx, key.ID, 7)).To(Succeed())
	})

	It("rotates a key that encrypts", func(ctx SpecContext) {
		kms := session.KMS()
		key, err := kms.CreateKey(ctx, cloudaws.KMSKey{}, cloudaws.CreateKeyOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(kms.EnableKeyRotation(ctx, key.ID)).To(Succeed())
		Expect(kms.ScheduleKeyDeletion(ctx, key.ID, 7)).To(Succeed())
	})

	It("keeps what is written once", func(ctx SpecContext) {
		s3 := session.S3(cloudaws.S3Options{PathStyle: true})
		Expect(s3.CreateBucket(ctx, name, cloudaws.CreateBucketOptions{ObjectLock: true})).To(Succeed())
		Expect(s3.GetDefaultRetention(ctx, name)).To(BeNil())
		Expect(s3.SetDefaultRetention(ctx, name, cloudaws.DefaultRetention{Mode: cloudaws.LockGovernance, Days: 1})).To(Succeed())
		Expect(s3.GetDefaultRetention(ctx, name)).To(Equal(&cloudaws.DefaultRetention{Mode: cloudaws.LockGovernance, Days: 1}))
		Expect(s3.BlockPublicAccess(ctx, name)).To(Succeed())

		ref := cloudaws.S3ObjectRef{Bucket: name, Key: "audit/1.json"}
		until := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
		Expect(s3.PutObject(ctx, ref, strings.NewReader("{}"), cloudaws.PutObjectOptions{Retention: &cloudaws.Retention{Mode: cloudaws.LockCompliance, Until: until}})).To(Succeed())
		kept, err := s3.GetRetention(ctx, ref)
		Expect(err).NotTo(HaveOccurred())
		Expect(kept.Mode).To(Equal(cloudaws.LockCompliance))
		Expect(kept.Until).To(BeTemporally("==", until))
		Expect(s3.SetRetention(ctx, ref, cloudaws.Retention{Mode: cloudaws.LockCompliance, Until: until.Add(time.Hour)})).To(Succeed())
		Expect(s3.SetLegalHold(ctx, ref, true)).To(Succeed())
		Expect(s3.SetLegalHold(ctx, ref, false)).To(Succeed())

		object, err := s3.GetObject(ctx, ref)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(object.Body.Close)
		Expect(io.ReadAll(object.Body)).To(BeEquivalentTo("{}"))
	})

	It("knows a bucket that keeps nothing", func(ctx SpecContext) {
		s3, bucket := session.S3(cloudaws.S3Options{PathStyle: true}), name+"-open"
		Expect(s3.CreateBucket(ctx, bucket, cloudaws.CreateBucketOptions{})).To(Succeed())
		_, err := s3.GetDefaultRetention(ctx, bucket)
		Expect(cloudaws.IsNotFound(err)).To(BeTrue(), "%v", err)
		err = s3.SetDefaultRetention(ctx, bucket, cloudaws.DefaultRetention{Mode: cloudaws.LockGovernance, Days: 1})
		Expect(cloudaws.IsNotFound(err)).To(BeTrue(), "%v", err)
	})
})
