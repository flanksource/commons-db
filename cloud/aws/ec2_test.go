package aws_test

import (
	"net/http"
	"net/url"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
)

var _ = Describe("EC2", func() {
	var (
		client  *cloudaws.EC2
		asked   []url.Values
		answers map[string]string
		// statuses are those of the first answers. After them it is 200.
		statuses []int
		failure  string
	)
	version := []string{"2016-11-15"}

	BeforeEach(func() {
		asked, answers, statuses, failure = nil, map[string]string{}, nil, "InternalError"
		session, _ := fakeAWS(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			expectSigned(r, "ec2")
			form := readForm(r)
			asked = append(asked, form)
			if len(statuses) > 0 {
				w.WriteHeader(statuses[0])
				statuses = statuses[1:]
				_, _ = w.Write([]byte(`<Response><Errors><Error><Code>` + failure + `</Code><Message>m</Message></Error></Errors><RequestID>r</RequestID></Response>`))
				return
			}
			_, _ = w.Write([]byte(`<R>` + answers[form.Get("Action")+form.Get("NextToken")] + `</R>`))
		})
		client = session.EC2()
	})

	It("makes one instance, and every new one, refuse IMDSv1", func(ctx SpecContext) {
		answers["DescribeInstances"] = `<reservationSet><item><instancesSet><item><instanceId>i-1</instanceId><metadataOptions><state>applied</state><httpTokens>optional</httpTokens><httpEndpoint>enabled</httpEndpoint></metadataOptions></item></instancesSet></item></reservationSet>`
		answers["ModifyInstanceMetadataOptions"] = `<instanceId>i-1</instanceId><instanceMetadataOptions><state>pending</state><httpTokens>required</httpTokens></instanceMetadataOptions>`
		Expect(client.RequireIMDSv2(ctx, "i-1", 1)).To(Equal(cloudaws.IMDSPending))
		Expect(client.RequireIMDSv2ByDefault(ctx, cloudaws.IMDSDefaults{HopLimit: 2, Enforce: true})).To(Succeed())
		Expect(client.RequireIMDSv2ByDefault(ctx, cloudaws.IMDSDefaults{HopLimit: 2})).To(Succeed())
		_, err := client.RequireIMDSv2(ctx, "i-1", 0)
		Expect(err).To(HaveOccurred())
		Expect(client.RequireIMDSv2ByDefault(ctx, cloudaws.IMDSDefaults{})).NotTo(Succeed())
		Expect(asked).To(Equal([]url.Values{
			{"Action": {"DescribeInstances"}, "Version": version, "InstanceId.1": {"i-1"}},
			{"Action": {"ModifyInstanceMetadataOptions"}, "Version": version, "InstanceId": {"i-1"}, "HttpEndpoint": {"enabled"}, "HttpTokens": {"required"}, "HttpPutResponseHopLimit": {"1"}},
			{"Action": {"ModifyInstanceMetadataDefaults"}, "Version": version, "HttpTokens": {"required"}, "HttpTokensEnforced": {"enabled"}, "HttpPutResponseHopLimit": {"2"}},
			{"Action": {"ModifyInstanceMetadataDefaults"}, "Version": version, "HttpTokens": {"required"}, "HttpTokensEnforced": {"disabled"}, "HttpPutResponseHopLimit": {"2"}},
		}))
	})

	It("leaves an instance without metadata alone, and does not guess", func(ctx SpecContext) {
		_, err := client.RequireIMDSv2(ctx, "i-1", 1)
		Expect(err).To(HaveOccurred())
		answers["DescribeInstances"] = `<reservationSet><item><instancesSet><item><metadataOptions><httpEndpoint>disabled</httpEndpoint></metadataOptions></item></instancesSet></item></reservationSet>`
		Expect(client.RequireIMDSv2(ctx, "i-1", 1)).To(Equal(cloudaws.IMDSDisabled))
		Expect(asked).To(HaveLen(2))
		answers["DescribeInstances"] = `<reservationSet><item><instancesSet><item><metadataOptions><httpEndpoint>enabled</httpEndpoint></metadataOptions></item></instancesSet></item></reservationSet>`
		_, err = client.RequireIMDSv2(ctx, "i-1", 1)
		Expect(err).To(MatchError(ContainSubstring("unknown state")))
	})

	It("turns metadata on for no instance", func(ctx SpecContext) {
		answers["DescribeInstances"] = `<reservationSet><item><instancesSet><item><metadataOptions><httpEndpoint></httpEndpoint></metadataOptions></item></instancesSet></item></reservationSet>`
		_, err := client.RequireIMDSv2(ctx, "i-1", 1)
		Expect(err).To(HaveOccurred())
		Expect(asked).To(HaveLen(1))

		changes := 0
		session, _ := fakeAWS(func(w http.ResponseWriter, r *http.Request) {
			if readForm(r).Get("Action") == "DescribeInstances" {
				_, _ = w.Write([]byte(`<R><reservationSet><item><instancesSet><item><metadataOptions><httpEndpoint>enabled</httpEndpoint></metadataOptions></item></instancesSet></item></reservationSet></R>`))
				return
			}
			changes++
			w.WriteHeader(http.StatusInternalServerError)
		})
		_, err = session.EC2().RequireIMDSv2(ctx, "i-1", 1)
		Expect(err).To(HaveOccurred())
		Expect(changes).To(Equal(1), "somebody can have turned it off since the first")
	})

	It("creates a VPC with a subnet, tagged from the start", func(ctx SpecContext) {
		tags := cloudaws.Tags{{Key: "Name", Value: "telltale"}}
		answers["CreateVpc"] = `<vpc><vpcId>vpc-1</vpcId><state>pending</state><cidrBlock>10.0.0.0/16</cidrBlock><tagSet><item><key>Name</key><value>telltale</value></item></tagSet></vpc>`
		answers["CreateSubnet"] = `<subnet><subnetId>subnet-1</subnetId><state>pending</state><vpcId>vpc-1</vpcId><cidrBlock>10.0.1.0/24</cidrBlock><availabilityZone>eu-west-2a</availabilityZone></subnet>`

		Expect(client.CreateVPC(ctx, cloudaws.VPC{CIDR: "10.0.0.0/16", Tags: tags})).To(Equal(&cloudaws.VPC{ID: "vpc-1", State: "pending", CIDR: "10.0.0.0/16", Tags: tags}))
		Expect(client.EnableDNS(ctx, "vpc-1")).To(Succeed())
		subnet := cloudaws.Subnet{VPCID: "vpc-1", CIDR: "10.0.1.0/24", AvailabilityZone: "eu-west-2a"}
		made, err := client.CreateSubnet(ctx, subnet)
		Expect(err).NotTo(HaveOccurred())
		subnet.ID, subnet.State = "subnet-1", "pending"
		Expect(*made).To(Equal(subnet))
		Expect(client.DeleteSubnet(ctx, "subnet-1")).To(Succeed())
		Expect(client.DeleteVPC(ctx, "vpc-1")).To(Succeed())

		Expect(asked).To(Equal([]url.Values{
			{"Action": {"CreateVpc"}, "Version": version, "CidrBlock": {"10.0.0.0/16"}, "TagSpecification.1.ResourceType": {"vpc"}, "TagSpecification.1.Tag.1.Key": {"Name"}, "TagSpecification.1.Tag.1.Value": {"telltale"}},
			{"Action": {"ModifyVpcAttribute"}, "Version": version, "VpcId": {"vpc-1"}, "EnableDnsSupport.Value": {"true"}},
			{"Action": {"ModifyVpcAttribute"}, "Version": version, "VpcId": {"vpc-1"}, "EnableDnsHostnames.Value": {"true"}},
			{"Action": {"CreateSubnet"}, "Version": version, "VpcId": {"vpc-1"}, "CidrBlock": {"10.0.1.0/24"}, "AvailabilityZone": {"eu-west-2a"}},
			{"Action": {"DeleteSubnet"}, "Version": version, "SubnetId": {"subnet-1"}},
			{"Action": {"DeleteVpc"}, "Version": version, "VpcId": {"vpc-1"}},
		}))
	})

	It("finds what matches, on every page", func(ctx SpecContext) {
		answers["DescribeVpcs"] = `<vpcSet><item><vpcId>vpc-1</vpcId></item></vpcSet><nextToken>two</nextToken>`
		answers["DescribeVpcstwo"] = `<vpcSet><item><vpcId>vpc-2</vpcId></item></vpcSet>`
		Expect(client.DescribeVPCs(ctx, cloudaws.Filters{"tag:Name": {"a", "b"}, "state": {"available"}})).To(Equal([]cloudaws.VPC{{ID: "vpc-1"}, {ID: "vpc-2"}}))
		Expect(asked[0]).To(Equal(url.Values{"Action": {"DescribeVpcs"}, "Version": version, "Filter.1.Name": {"state"}, "Filter.1.Value.1": {"available"},
			"Filter.2.Name": {"tag:Name"}, "Filter.2.Value.1": {"a"}, "Filter.2.Value.2": {"b"}}))
		answers["DescribeSubnets"] = `<subnetSet><item><subnetId>subnet-1</subnetId></item></subnetSet><nextToken>again</nextToken>`
		answers["DescribeSubnetsagain"] = answers["DescribeSubnets"]
		_, err := client.DescribeSubnets(ctx, nil)
		Expect(err).To(MatchError(ContainSubstring("same page")))
	})

	It("lets traffic through a security group", func(ctx SpecContext) {
		answers["AuthorizeSecurityGroupIngress"], answers["RevokeSecurityGroupEgress"] = `<return>true</return>`, `<return>true</return>`
		answers["CreateSecurityGroup"] = `<groupId>sg-1</groupId>`
		answers["DescribeSecurityGroups"] = `<securityGroupInfo><item><groupId>sg-1</groupId><groupName>broker</groupName><groupDescription>d</groupDescription><vpcId>vpc-1</vpcId></item></securityGroupInfo>`
		group := cloudaws.SecurityGroup{Name: "broker", Description: "d", VPCID: "vpc-1"}
		Expect(client.CreateSecurityGroup(ctx, group)).To(Equal("sg-1"))
		group.ID = "sg-1"
		Expect(client.DescribeSecurityGroups(ctx, nil)).To(Equal([]cloudaws.SecurityGroup{group}))
		https := cloudaws.Rule{Protocol: "tcp", FromPort: 443, ToPort: 443, CIDRs: []string{"10.0.0.0/16", "fd00::/8"}, SecurityGroupIDs: []string{"sg-2"}, Description: "HTTPS"}
		Expect(client.AllowRule(ctx, "sg-1", cloudaws.Ingress, https)).To(Succeed())
		Expect(client.RevokeRule(ctx, "sg-1", cloudaws.Egress, cloudaws.Rule{Protocol: "-1", CIDRs: []string{"0.0.0.0/0"}, Description: "ignored"})).To(Succeed())
		Expect(client.DeleteSecurityGroup(ctx, "sg-1")).To(Succeed())
		Expect(asked[2:4]).To(Equal([]url.Values{
			{"Action": {"AuthorizeSecurityGroupIngress"}, "Version": version, "GroupId": {"sg-1"}, "IpPermissions.1.IpProtocol": {"tcp"}, "IpPermissions.1.FromPort": {"443"}, "IpPermissions.1.ToPort": {"443"},
				"IpPermissions.1.IpRanges.1.CidrIp": {"10.0.0.0/16"}, "IpPermissions.1.IpRanges.1.Description": {"HTTPS"},
				"IpPermissions.1.Ipv6Ranges.1.CidrIpv6": {"fd00::/8"}, "IpPermissions.1.Ipv6Ranges.1.Description": {"HTTPS"},
				"IpPermissions.2.IpProtocol": {"tcp"}, "IpPermissions.2.FromPort": {"443"}, "IpPermissions.2.ToPort": {"443"},
				"IpPermissions.2.Groups.1.GroupId": {"sg-2"}, "IpPermissions.2.Groups.1.Description": {"HTTPS"}},
			{"Action": {"RevokeSecurityGroupEgress"}, "Version": version, "GroupId": {"sg-1"}, "IpPermissions.1.IpProtocol": {"-1"}, "IpPermissions.1.IpRanges.1.CidrIp": {"0.0.0.0/0"}},
		}))
	})

	DescribeTable("adds no rule that says too little", func(ctx SpecContext, rule cloudaws.Rule) {
		Expect(client.AllowRule(ctx, "sg-1", cloudaws.Ingress, rule)).NotTo(Succeed())
		Expect(asked).To(BeEmpty())
	},
		Entry("no protocol", cloudaws.Rule{CIDRs: []string{"10.0.0.0/8"}}),
		Entry("no other side", cloudaws.Rule{Protocol: "tcp", FromPort: 443, ToPort: 443}),
		Entry("a protocol whose ports EC2 ignores", cloudaws.Rule{Protocol: "132", FromPort: 443, ToPort: 443, CIDRs: []string{"10.0.0.0/8"}}),
		Entry("ports of every protocol", cloudaws.Rule{Protocol: "-1", FromPort: 443, ToPort: 443, CIDRs: []string{"10.0.0.0/8"}}),
		Entry("ports the wrong way round", cloudaws.Rule{Protocol: "tcp", FromPort: 443, ToPort: 80, CIDRs: []string{"10.0.0.0/8"}}),
		Entry("every ICMP type, but one code", cloudaws.Rule{Protocol: "icmp", FromPort: -1, ToPort: 0, CIDRs: []string{"10.0.0.0/8"}}),
		Entry("the number of a protocol that has ports", cloudaws.Rule{Protocol: "6", CIDRs: []string{"10.0.0.0/8"}}),
		Entry("the number of one, written otherwise", cloudaws.Rule{Protocol: "06", CIDRs: []string{"10.0.0.0/8"}}),
		Entry("no protocol at all", cloudaws.Rule{Protocol: "sctp", CIDRs: []string{"10.0.0.0/8"}}),
		Entry("no CIDR", cloudaws.Rule{Protocol: "tcp", CIDRs: []string{"10.0.0.1"}}),
	)

	It("says when a rule was not taken away, though the answer is 200", func(ctx SpecContext) {
		rule := cloudaws.Rule{Protocol: "tcp", FromPort: 443, ToPort: 443, CIDRs: []string{"10.0.0.0/8"}}
		answers["RevokeSecurityGroupIngress"] = `<return>true</return>`
		Expect(client.RevokeRule(ctx, "sg-1", cloudaws.Ingress, rule)).To(Succeed())
		answers["RevokeSecurityGroupIngress"] = `<return>true</return><unknownIpPermissionSet><item><ipProtocol>tcp</ipProtocol><fromPort>443</fromPort><toPort>443</toPort></item></unknownIpPermissionSet>`
		Expect(cloudaws.IsNotFound(client.RevokeRule(ctx, "sg-1", cloudaws.Ingress, rule))).To(BeTrue())
		for _, unclear := range []string{`<return>false</return>`, ``} {
			answers["RevokeSecurityGroupIngress"] = unclear
			err := client.RevokeRule(ctx, "sg-1", cloudaws.Ingress, rule)
			Expect(err).To(HaveOccurred())
			Expect(cloudaws.IsNotFound(err)).To(BeFalse())
		}
		answers["RevokeSecurityGroupIngress"] = `<return>true</return>`
		Expect(client.RevokeRule(ctx, "sg-1", cloudaws.Ingress, cloudaws.Rule{Protocol: "50", CIDRs: []string{"10.0.0.0/8"}})).To(Succeed())
		Expect(asked[len(asked)-1]).NotTo(HaveKey("IpPermissions.1.FromPort"))
	})

	It("reaches AWS from a VPC through an interface or a gateway", func(ctx SpecContext) {
		answers["CreateVpcEndpoint"] = `<vpcEndpoint><vpcEndpointId>vpce-1</vpcEndpointId><state>pending</state><privateDnsEnabled>true</privateDnsEnabled><subnetIdSet><item>subnet-1</item></subnetIdSet><groupSet><item><groupId>sg-1</groupId></item></groupSet></vpcEndpoint>`
		kms := cloudaws.VPCEndpoint{VPCID: "vpc-1", ServiceName: "com.amazonaws.eu-west-2.kms", SubnetIDs: []string{"subnet-1"}, SecurityGroupIDs: []string{"sg-1"}, PrivateDNS: true}
		Expect(client.CreateVPCEndpoint(ctx, kms)).To(Equal(&cloudaws.VPCEndpoint{ID: "vpce-1", State: "pending", SubnetIDs: []string{"subnet-1"}, SecurityGroupIDs: []string{"sg-1"}, PrivateDNS: true}))
		_, err := client.CreateVPCEndpoint(ctx, cloudaws.VPCEndpoint{VPCID: "vpc-1", ServiceName: "com.amazonaws.eu-west-2.s3", RouteTableIDs: []string{"rtb-1"}})
		Expect(err).NotTo(HaveOccurred())
		for _, wrong := range []cloudaws.VPCEndpoint{{}, {SubnetIDs: []string{"s"}, RouteTableIDs: []string{"r"}}, {RouteTableIDs: []string{"r"}, PrivateDNS: true}} {
			_, err = client.CreateVPCEndpoint(ctx, wrong)
			Expect(err).To(HaveOccurred())
		}
		Expect(asked).To(Equal([]url.Values{
			{"Action": {"CreateVpcEndpoint"}, "Version": version, "VpcId": {"vpc-1"}, "ServiceName": {"com.amazonaws.eu-west-2.kms"}, "VpcEndpointType": {"Interface"}, "PrivateDnsEnabled": {"true"}, "SubnetId.1": {"subnet-1"}, "SecurityGroupId.1": {"sg-1"}},
			{"Action": {"CreateVpcEndpoint"}, "Version": version, "VpcId": {"vpc-1"}, "ServiceName": {"com.amazonaws.eu-west-2.s3"}, "VpcEndpointType": {"Gateway"}, "RouteTableId.1": {"rtb-1"}},
		}))
	})

	It("says when an endpoint was not deleted, though the answer is 200", func(ctx SpecContext) {
		Expect(client.DeleteVPCEndpoint(ctx, "vpce-1")).To(Succeed())
		answers["DeleteVpcEndpoints"] = `<unsuccessful><item><error><code>InvalidVpcEndpointId.NotFound</code><message>gone</message></error><resourceId>vpce-1</resourceId></item></unsuccessful>`
		err := client.DeleteVPCEndpoint(ctx, "vpce-1")
		Expect(cloudaws.IsNotFound(err)).To(BeTrue(), "%v", err)
	})

	DescribeTable("tells what is there from what is not", func(ctx SpecContext, code string, missing, exists bool) {
		statuses, failure = []int{http.StatusBadRequest}, code
		err := client.DeleteVPC(ctx, "vpc-1")
		Expect([]bool{cloudaws.IsNotFound(err), cloudaws.IsAlreadyExists(err)}).To(Equal([]bool{missing, exists}), "%v", err)
	},
		Entry("missing", "InvalidVpcID.NotFound", true, false),
		Entry("there", "InvalidGroup.Duplicate", false, true),
		Entry("in use", "DependencyViolation", false, false),
	)

	It("repeats a read, and a creation only when it was turned away", func(ctx SpecContext) {
		statuses = []int{http.StatusInternalServerError}
		_, err := client.DescribeVPCs(ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(asked).To(HaveLen(2))
		statuses = []int{http.StatusInternalServerError}
		_, err = client.CreateVPC(ctx, cloudaws.VPC{CIDR: "10.0.0.0/16"})
		Expect(err).To(MatchError(ContainSubstring("InternalError")))
		Expect(asked).To(HaveLen(3))
		statuses, failure = []int{http.StatusServiceUnavailable}, "RequestLimitExceeded"
		_, err = client.CreateVPC(ctx, cloudaws.VPC{CIDR: "10.0.0.0/16"})
		Expect(err).NotTo(HaveOccurred())
		Expect(asked).To(HaveLen(5))
	})
})
