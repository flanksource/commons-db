package aws

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const ec2APIVersion = "2016-11-15"

// EC2 is the Elastic Compute Cloud client (query protocol): networks, and how
// instances reach their metadata.
type EC2 struct {
	svc *service
	// creating is for what would be there twice if it were repeated, or would undo
	// what somebody did since the first.
	creating *service
}

// EC2 returns the EC2 client.
func (s *Session) EC2() *EC2 {
	return &EC2{svc: s.newService(ServiceEC2, "ec2", "ec2"), creating: s.newService(ServiceEC2, "ec2", "ec2").once()}
}

func (c *EC2) query(ctx context.Context, operation string, params url.Values, out any) error {
	return c.svc.queryCall(ctx, ec2APIVersion, operation, params, out)
}

func (c *EC2) create(ctx context.Context, operation string, params url.Values, out any) error {
	return c.creating.queryCall(ctx, ec2APIVersion, operation, params, out)
}

// What RequireIMDSv2 has done.
const (
	IMDSApplied = "applied"
	// IMDSPending is until EC2 has done it, or until a stopped instance starts.
	IMDSPending = "pending"
	// IMDSDisabled is for an instance without metadata, which is left as it is.
	IMDSDisabled = "disabled"
)

// RequireIMDSv2 makes an instance refuse IMDSv1, and returns how far that is.
// hopLimit is how many network hops away a reader can be: 1 is the instance itself,
// and containers with a network of their own need 2.
func (c *EC2) RequireIMDSv2(ctx context.Context, instanceID string, hopLimit int) (string, error) {
	if err := validHopLimit(hopLimit); err != nil {
		return "", err
	}
	// The other settings are only sure to be taken along with enabled, which must not
	// turn on what somebody turned off. EC2 cannot make sure of that by itself: who
	// turns it off between these two calls has to do it again.
	var there struct {
		Endpoints []string `xml:"reservationSet>item>instancesSet>item>metadataOptions>httpEndpoint"`
	}
	if err := c.query(ctx, "DescribeInstances", url.Values{"InstanceId.1": {instanceID}}, &there); err != nil {
		return "", err
	}
	switch {
	case slices.Equal(there.Endpoints, []string{IMDSDisabled}):
		return IMDSDisabled, nil
	case !slices.Equal(there.Endpoints, []string{"enabled"}):
		return "", fmt.Errorf("aws ec2: DescribeInstances does not say whether %s has metadata, but %q", instanceID, there.Endpoints)
	}
	var out struct {
		State string `xml:"instanceMetadataOptions>state"`
	}
	err := c.create(ctx, "ModifyInstanceMetadataOptions", url.Values{"InstanceId": {instanceID}, "HttpEndpoint": {"enabled"},
		"HttpTokens": {"required"}, "HttpPutResponseHopLimit": {fmt.Sprint(hopLimit)}}, &out)
	if err == nil && out.State != IMDSApplied && out.State != IMDSPending {
		err = fmt.Errorf("aws ec2: requiring IMDSv2 on %s was accepted, with the unknown state %q", instanceID, out.State)
	}
	return out.State, err
}

func validHopLimit(limit int) error {
	if limit < 1 || limit > 64 {
		return fmt.Errorf("aws ec2: want an IMDS hop limit of 1 to 64, got %d", limit)
	}
	return nil
}

// IMDSDefaults are for the instances that are launched from now on in the
// session's account and region.
type IMDSDefaults struct {
	HopLimit int
	// Enforce fails every launch that asks for IMDSv1. Without it, a launch can still
	// override the default.
	Enforce bool
}

// RequireIMDSv2ByDefault makes new instances refuse IMDSv1. Those that are there
// stay as they are.
func (c *EC2) RequireIMDSv2ByDefault(ctx context.Context, defaults IMDSDefaults) error {
	if err := validHopLimit(defaults.HopLimit); err != nil {
		return err
	}
	enforced := "disabled"
	if defaults.Enforce {
		enforced = "enabled"
	}
	return c.query(ctx, "ModifyInstanceMetadataDefaults", url.Values{"HttpTokens": {"required"}, "HttpTokensEnforced": {enforced},
		"HttpPutResponseHopLimit": {fmt.Sprint(defaults.HopLimit)}}, nil)
}

// Filters select what to describe, such as {"vpc-id": {"vpc-1"}} or
// {"tag:Name": {"telltale"}}. An item must match every name, by any of its values.
type Filters map[string][]string

func (f Filters) params() url.Values {
	params := url.Values{}
	for i, name := range slices.Sorted(maps.Keys(f)) {
		prefix := fmt.Sprintf("Filter.%d", i+1)
		params.Set(prefix+".Name", name)
		setList(params, prefix+".Value", f[name])
	}
	return params
}

func setList(params url.Values, name string, values []string) {
	for i, value := range values {
		params.Set(fmt.Sprintf("%s.%d", name, i+1), value)
	}
}

// Tags of a resource. They are set while it is created, so that it can be found
// even if whoever created it stopped right after.
type Tags []Tag

// Tag is one of a resource's Tags.
type Tag struct {
	Key   string `xml:"key"`
	Value string `xml:"value"`
}

func (t Tags) set(params url.Values, resourceType string) {
	if len(t) == 0 {
		return
	}
	params.Set("TagSpecification.1.ResourceType", resourceType)
	for i, tag := range t {
		prefix := fmt.Sprintf("TagSpecification.1.Tag.%d", i+1)
		params.Set(prefix+".Key", tag.Key)
		params.Set(prefix+".Value", tag.Value)
	}
}

// describe reads every page of a list.
func describe[T any](ctx context.Context, c *EC2, operation string, filters Filters, page func(params url.Values) ([]T, string, error)) ([]T, error) {
	params, seen := filters.params(), map[string]bool{}
	var all []T
	for {
		items, next, err := page(params)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
		if next == "" {
			return all, nil
		}
		if seen[next] {
			return nil, fmt.Errorf("aws ec2 %s: the same page came twice", operation)
		}
		seen[next] = true
		params.Set("NextToken", next)
	}
}

// VPC is a virtual private cloud.
type VPC struct {
	// ID and State are set by EC2.
	ID    string `xml:"vpcId"`
	State string `xml:"state"`
	CIDR  string `xml:"cidrBlock"`
	Tags  Tags   `xml:"tagSet>item"`
}

// DescribeVPCs lists VPCs.
func (c *EC2) DescribeVPCs(ctx context.Context, filters Filters) ([]VPC, error) {
	return describe(ctx, c, "DescribeVpcs", filters, func(params url.Values) ([]VPC, string, error) {
		var out struct {
			Items []VPC  `xml:"vpcSet>item"`
			Next  string `xml:"nextToken"`
		}
		err := c.query(ctx, "DescribeVpcs", params, &out)
		return out.Items, out.Next, err
	})
}

// CreateVPC creates a VPC with a CIDR and tags.
func (c *EC2) CreateVPC(ctx context.Context, vpc VPC) (*VPC, error) {
	params := url.Values{"CidrBlock": {vpc.CIDR}}
	vpc.Tags.set(params, "vpc")
	var out struct {
		VPC VPC `xml:"vpc"`
	}
	if err := c.create(ctx, "CreateVpc", params, &out); err != nil {
		return nil, err
	}
	return &out.VPC, nil
}

// EnableDNS gives a VPC a resolver and names for its hosts. The private names of
// an interface endpoint need both.
func (c *EC2) EnableDNS(ctx context.Context, vpcID string) error {
	for _, attribute := range []string{"EnableDnsSupport", "EnableDnsHostnames"} {
		if err := c.query(ctx, "ModifyVpcAttribute", url.Values{"VpcId": {vpcID}, attribute + ".Value": {"true"}}, nil); err != nil {
			return err
		}
	}
	return nil
}

// DeleteVPC deletes a VPC, which must have nothing left in it.
func (c *EC2) DeleteVPC(ctx context.Context, id string) error {
	return c.query(ctx, "DeleteVpc", url.Values{"VpcId": {id}}, nil)
}

// Subnet is a range of a VPC in one availability zone.
type Subnet struct {
	// ID and State are set by EC2.
	ID               string `xml:"subnetId"`
	State            string `xml:"state"`
	VPCID            string `xml:"vpcId"`
	CIDR             string `xml:"cidrBlock"`
	AvailabilityZone string `xml:"availabilityZone"`
	Tags             Tags   `xml:"tagSet>item"`
}

// DescribeSubnets lists subnets.
func (c *EC2) DescribeSubnets(ctx context.Context, filters Filters) ([]Subnet, error) {
	return describe(ctx, c, "DescribeSubnets", filters, func(params url.Values) ([]Subnet, string, error) {
		var out struct {
			Items []Subnet `xml:"subnetSet>item"`
			Next  string   `xml:"nextToken"`
		}
		err := c.query(ctx, "DescribeSubnets", params, &out)
		return out.Items, out.Next, err
	})
}

// CreateSubnet creates a subnet. EC2 picks the availability zone if there is none.
func (c *EC2) CreateSubnet(ctx context.Context, subnet Subnet) (*Subnet, error) {
	params := url.Values{"VpcId": {subnet.VPCID}, "CidrBlock": {subnet.CIDR}}
	if subnet.AvailabilityZone != "" {
		params.Set("AvailabilityZone", subnet.AvailabilityZone)
	}
	subnet.Tags.set(params, "subnet")
	var out struct {
		Subnet Subnet `xml:"subnet"`
	}
	if err := c.create(ctx, "CreateSubnet", params, &out); err != nil {
		return nil, err
	}
	return &out.Subnet, nil
}

// DeleteSubnet deletes a subnet.
func (c *EC2) DeleteSubnet(ctx context.Context, id string) error {
	return c.query(ctx, "DeleteSubnet", url.Values{"SubnetId": {id}}, nil)
}

// SecurityGroup is a firewall around network interfaces.
type SecurityGroup struct {
	// ID is set by EC2.
	ID          string `xml:"groupId"`
	Name        string `xml:"groupName"`
	Description string `xml:"groupDescription"`
	VPCID       string `xml:"vpcId"`
	Tags        Tags   `xml:"tagSet>item"`
}

// DescribeSecurityGroups lists security groups, without their rules.
func (c *EC2) DescribeSecurityGroups(ctx context.Context, filters Filters) ([]SecurityGroup, error) {
	return describe(ctx, c, "DescribeSecurityGroups", filters, func(params url.Values) ([]SecurityGroup, string, error) {
		var out struct {
			Items []SecurityGroup `xml:"securityGroupInfo>item"`
			Next  string          `xml:"nextToken"`
		}
		err := c.query(ctx, "DescribeSecurityGroups", params, &out)
		return out.Items, out.Next, err
	})
}

// CreateSecurityGroup creates a group and returns its ID. It lets nothing in, and
// everything out. A name that the VPC has is an error satisfying IsAlreadyExists.
func (c *EC2) CreateSecurityGroup(ctx context.Context, group SecurityGroup) (string, error) {
	params := url.Values{"GroupName": {group.Name}, "GroupDescription": {group.Description}, "VpcId": {group.VPCID}}
	group.Tags.set(params, "security-group")
	var out struct {
		ID string `xml:"groupId"`
	}
	err := c.create(ctx, "CreateSecurityGroup", params, &out)
	return out.ID, err
}

// DeleteSecurityGroup deletes a group that nothing uses.
func (c *EC2) DeleteSecurityGroup(ctx context.Context, id string) error {
	return c.query(ctx, "DeleteSecurityGroup", url.Values{"GroupId": {id}}, nil)
}

// Rule lets traffic through a security group.
type Rule struct {
	// Protocol is tcp, udp, icmp or icmpv6, or -1 for everything, or the number of
	// another protocol, which has no ports.
	Protocol string
	// FromPort and ToPort are the type and code for icmp and icmpv6, where -1 is all.
	FromPort, ToPort int
	// CIDRs, IPv4 or IPv6, and SecurityGroupIDs are the other side of it.
	CIDRs            []string
	SecurityGroupIDs []string
	Description      string
}

func (r Rule) hasPorts() bool {
	return r.Protocol == "tcp" || r.Protocol == "udp" || r.Protocol == "icmp" || r.Protocol == "icmpv6"
}

func (r Rule) validPorts() error {
	number, err := strconv.Atoi(r.Protocol)
	valid := false
	switch r.Protocol {
	case "tcp", "udp":
		valid = r.FromPort >= 0 && r.FromPort <= r.ToPort && r.ToPort <= 65535
	case "icmp", "icmpv6":
		valid = r.FromPort >= -1 && r.FromPort <= 255 && r.ToPort >= -1 && r.ToPort <= 255 && (r.FromPort != -1 || r.ToPort == -1)
	case "1", "6", "17", "58":
		return fmt.Errorf("aws ec2: a rule needs the name of protocol %s, not its number", r.Protocol)
	default:
		// EC2 opens every port of these, whatever the ports say.
		valid = err == nil && strconv.Itoa(number) == r.Protocol && number >= -1 && number <= 255 && r.FromPort == 0 && r.ToPort == 0
	}
	if !valid {
		return fmt.Errorf("aws ec2: invalid protocol %q with ports %d to %d in a rule", r.Protocol, r.FromPort, r.ToPort)
	}
	return nil
}

func (r Rule) params(groupID string) (url.Values, error) {
	if r.Protocol == "" || len(r.CIDRs)+len(r.SecurityGroupIDs) == 0 {
		return nil, fmt.Errorf("aws ec2: a rule needs a protocol and another side, got %+v", r)
	}
	params := url.Values{"GroupId": {groupID}}
	if err := r.validPorts(); err != nil {
		return nil, err
	}
	permission := 0
	next := func() {
		permission++
		prefix := fmt.Sprintf("IpPermissions.%d.", permission)
		params.Set(prefix+"IpProtocol", r.Protocol)
		if r.hasPorts() {
			params.Set(prefix+"FromPort", fmt.Sprint(r.FromPort))
			params.Set(prefix+"ToPort", fmt.Sprint(r.ToPort))
		}
	}
	counts := map[string]int{}
	add := func(list, field, value string) {
		counts[list]++
		prefix := fmt.Sprintf("IpPermissions.%d.%s.%d.", permission, list, counts[list])
		params.Set(prefix+field, value)
		if r.Description != "" {
			params.Set(prefix+"Description", r.Description)
		}
	}
	if len(r.CIDRs) > 0 {
		next()
	}
	for _, cidr := range r.CIDRs {
		prefix, err := netip.ParsePrefix(cidr)
		switch {
		case err != nil:
			return nil, fmt.Errorf("aws ec2: invalid CIDR of a rule: %w", err)
		case prefix.Addr().Is4():
			add("IpRanges", "CidrIp", cidr)
		default:
			add("Ipv6Ranges", "CidrIpv6", cidr)
		}
	}
	if len(r.SecurityGroupIDs) > 0 {
		next()
	}
	for _, id := range r.SecurityGroupIDs {
		add("Groups", "GroupId", id)
	}
	return params, nil
}

// Direction is which way a Rule lets traffic through.
type Direction string

const (
	Ingress Direction = "Ingress"
	Egress  Direction = "Egress"
)

// AllowRule adds a rule to a group. One that is there is an error satisfying
// IsAlreadyExists.
func (c *EC2) AllowRule(ctx context.Context, groupID string, direction Direction, rule Rule) error {
	return c.rule(ctx, "AuthorizeSecurityGroup"+string(direction), groupID, rule)
}

// RevokeRule takes a rule away from a group, such as the one that lets everything
// out of a new group. It must be the whole rule: one that the group does not have in
// just that form is an error satisfying IsNotFound, and stays.
func (c *EC2) RevokeRule(ctx context.Context, groupID string, direction Direction, rule Rule) error {
	rule.Description = ""
	return c.rule(ctx, "RevokeSecurityGroup"+string(direction), groupID, rule)
}

func (c *EC2) rule(ctx context.Context, operation, groupID string, rule Rule) error {
	params, err := rule.params(groupID)
	if err != nil {
		return err
	}
	// In a default VPC, EC2 answers 200 also for a rule that it did not take away.
	var out struct {
		Return  string `xml:"return"`
		Unknown []struct {
			Protocol string `xml:"ipProtocol"`
		} `xml:"unknownIpPermissionSet>item"`
	}
	if err := c.query(ctx, operation, params, &out); err != nil {
		return err
	}
	if len(out.Unknown) > 0 {
		return &APIError{Service: ServiceEC2, Operation: operation, StatusCode: http.StatusOK, Code: "InvalidPermission.NotFound", Message: "the group has no such rule"}
	}
	if out.Return != "true" {
		return fmt.Errorf("aws ec2 %s: the answer does not say that it was done", operation)
	}
	return nil
}

// VPCEndpoint reaches an AWS service from a VPC without the internet.
type VPCEndpoint struct {
	// ID and State are set by EC2.
	ID    string `xml:"vpcEndpointId"`
	State string `xml:"state"`
	VPCID string `xml:"vpcId"`
	// ServiceName is com.amazonaws.<region>.<service>.
	ServiceName string `xml:"serviceName"`
	// SubnetIDs and SecurityGroupIDs are for an interface endpoint, and RouteTableIDs
	// for a gateway endpoint, which only S3 and DynamoDB have.
	SubnetIDs        []string `xml:"subnetIdSet>item"`
	SecurityGroupIDs []string `xml:"groupSet>item>groupId"`
	RouteTableIDs    []string `xml:"routeTableIdSet>item"`
	// PrivateDNS makes the service's own name resolve to an interface endpoint.
	PrivateDNS bool `xml:"privateDnsEnabled"`
	Tags       Tags `xml:"tagSet>item"`
}

// DescribeVPCEndpoints lists VPC endpoints.
func (c *EC2) DescribeVPCEndpoints(ctx context.Context, filters Filters) ([]VPCEndpoint, error) {
	return describe(ctx, c, "DescribeVpcEndpoints", filters, func(params url.Values) ([]VPCEndpoint, string, error) {
		var out struct {
			Items []VPCEndpoint `xml:"vpcEndpointSet>item"`
			Next  string        `xml:"nextToken"`
		}
		err := c.query(ctx, "DescribeVpcEndpoints", params, &out)
		return out.Items, out.Next, err
	})
}

// CreateVPCEndpoint creates a gateway endpoint if it has route tables, and else an
// interface endpoint. It works once its State is available.
func (c *EC2) CreateVPCEndpoint(ctx context.Context, endpoint VPCEndpoint) (*VPCEndpoint, error) {
	gateway := len(endpoint.RouteTableIDs) > 0
	if gateway == (len(endpoint.SubnetIDs) > 0) || gateway && (endpoint.PrivateDNS || len(endpoint.SecurityGroupIDs) > 0) {
		return nil, errors.New("aws ec2: a VPC endpoint needs either route tables alone, or subnets")
	}
	params := url.Values{"VpcId": {endpoint.VPCID}, "ServiceName": {endpoint.ServiceName}, "VpcEndpointType": {"Interface"}}
	if gateway {
		params.Set("VpcEndpointType", "Gateway")
	} else {
		params.Set("PrivateDnsEnabled", fmt.Sprint(endpoint.PrivateDNS))
	}
	setList(params, "RouteTableId", endpoint.RouteTableIDs)
	setList(params, "SubnetId", endpoint.SubnetIDs)
	setList(params, "SecurityGroupId", endpoint.SecurityGroupIDs)
	endpoint.Tags.set(params, "vpc-endpoint")
	var out struct {
		Endpoint VPCEndpoint `xml:"vpcEndpoint"`
	}
	if err := c.create(ctx, "CreateVpcEndpoint", params, &out); err != nil {
		return nil, err
	}
	return &out.Endpoint, nil
}

// DeleteVPCEndpoint deletes a VPC endpoint.
func (c *EC2) DeleteVPCEndpoint(ctx context.Context, id string) error {
	// EC2 answers 200 also for what it did not delete.
	var out struct {
		Failed []struct {
			Code    string `xml:"error>code"`
			Message string `xml:"error>message"`
		} `xml:"unsuccessful>item"`
	}
	if err := c.query(ctx, "DeleteVpcEndpoints", url.Values{"VpcEndpointId.1": {id}}, &out); err != nil {
		return err
	}
	if len(out.Failed) > 0 {
		return &APIError{Service: ServiceEC2, Operation: "DeleteVpcEndpoints", StatusCode: 200, Code: out.Failed[0].Code, Message: strings.TrimSpace(out.Failed[0].Message)}
	}
	return nil
}
