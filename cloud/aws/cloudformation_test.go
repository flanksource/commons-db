package aws_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
)

// fakeStacks is CloudFormation for one stack. It answers each operation with its
// answers in turn, and repeats the last.
type fakeStacks struct {
	answers map[string][]string
	asked   []url.Values
}

func (f *fakeStacks) handle(w http.ResponseWriter, r *http.Request) {
	defer GinkgoRecover()
	Expect(r.Header.Get("Authorization")).To(ContainSubstring("/cloudformation/aws4_request"))
	form := readForm(r)
	Expect(form.Get("Version")).To(Equal("2010-05-15"))
	f.asked = append(f.asked, form)
	action := form.Get("Action")
	answers := f.answers[action]
	if len(answers) == 0 {
		return
	}
	if len(answers) > 1 {
		f.answers[action] = answers[1:]
	}
	// An event is reported with the token of the request that caused it.
	answer := strings.ReplaceAll(answers[0], "$TOKEN", f.token("ExecuteChangeSet", "DeleteStack"))
	if strings.Contains(answer, "<Error>") {
		w.WriteHeader(http.StatusBadRequest)
	}
	_, _ = w.Write([]byte(answer))
}

func (f *fakeStacks) token(actions ...string) (token string) {
	for _, form := range f.asked {
		for _, action := range actions {
			if form.Get("Action") == action {
				token = form.Get("ClientRequestToken")
			}
		}
	}
	return token
}

func (f *fakeStacks) actions() (actions []string) {
	for _, form := range f.asked {
		if len(actions) == 0 || actions[len(actions)-1] != form.Get("Action") {
			actions = append(actions, form.Get("Action"))
		}
	}
	return actions
}

const (
	stackID     = "arn:aws:cloudformation:us-east-1:123456789012:stack/vault/1"
	changeSetID = "arn:aws:cloudformation:us-east-1:123456789012:changeSet/c/1"

	noStack = `<ErrorResponse><Error><Code>ValidationError</Code><Message>Stack with id vault does not exist</Message></Error></ErrorResponse>`
	created = `<R><CreateChangeSetResult><Id>` + changeSetID + `</Id><StackId>` + stackID + `</StackId></CreateChangeSetResult></R>`
)

func stackIs(status string) string {
	return `<R><DescribeStacksResult><Stacks><member><StackId>` + stackID + `</StackId><StackName>vault</StackName><StackStatus>` + status + `</StackStatus>
		<Outputs><member><OutputKey>Key</OutputKey><OutputValue>arn:key</OutputValue></member></Outputs></member></Stacks></DescribeStacksResult></R>`
}

func changeSetIs(status, reason, changes string) string {
	return fmt.Sprintf(`<R><DescribeChangeSetResult><Status>%s</Status><StatusReason>%s</StatusReason>%s</DescribeChangeSetResult></R>`, status, reason, changes)
}

func change(action, id, kind, replacement string) string {
	return fmt.Sprintf(`<member><Type>Resource</Type><ResourceChange><Action>%s</Action><LogicalResourceId>%s</LogicalResourceId><ResourceType>%s</ResourceType><Replacement>%s</Replacement></ResourceChange></member>`, action, id, kind, replacement)
}

func stackEvent(token, physical, logical, status, reason string) string {
	return fmt.Sprintf(`<member><ClientRequestToken>%s</ClientRequestToken><PhysicalResourceId>%s</PhysicalResourceId><LogicalResourceId>%s</LogicalResourceId><ResourceType>T</ResourceType><ResourceStatus>%s</ResourceStatus><ResourceStatusReason>%s</ResourceStatusReason></member>`, token, physical, logical, status, reason)
}

func stackEvents(members ...string) string {
	return `<R><DescribeStackEventsResult><StackEvents>` + strings.Join(members, "") + `</StackEvents></DescribeStackEventsResult></R>`
}

var _ = Describe("CloudFormation", func() {
	var (
		fake     *fakeStacks
		client   *cloudaws.CloudFormation
		template cloudaws.StackTemplate
	)

	BeforeEach(func() {
		fake = &fakeStacks{answers: map[string][]string{
			"DescribeStacks":    {noStack},
			"CreateChangeSet":   {created},
			"DescribeChangeSet": {changeSetIs("CREATE_IN_PROGRESS", "", ""), changeSetIs("CREATE_COMPLETE", "", `<Changes>`+change("Add", "Key", "AWS::KMS::Key", "")+`</Changes>`)},
		}}
		session, _ := fakeAWS(fake.handle)
		client = session.CloudFormation()
		template = cloudaws.StackTemplate{Name: "vault", Body: "Resources: {}", Parameters: map[string]string{"b": "2", "a": "1"},
			Tags: cloudaws.Tags{{Key: "owner", Value: "acme"}}, Capabilities: []string{cloudaws.CapabilityIAM}}
	})

	It("plans a stack that is not there, without making anything", func(ctx SpecContext) {
		plan, err := client.Plan(ctx, template)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.New).To(BeTrue())
		Expect(plan.Changes).To(Equal([]cloudaws.StackChange{{Action: "Add", LogicalID: "Key", Type: "AWS::KMS::Key"}}))

		asked := fake.asked[1]
		Expect(asked.Get("ClientToken")).NotTo(BeEmpty())
		Expect(asked.Get("ChangeSetName")).NotTo(BeEmpty())
		asked.Del("ClientToken")
		asked.Del("ChangeSetName")
		Expect(asked).To(Equal(url.Values{"Action": {"CreateChangeSet"}, "Version": {"2010-05-15"}, "StackName": {"vault"}, "ChangeSetType": {"CREATE"}, "TemplateBody": {"Resources: {}"},
			"Parameters.member.1.ParameterKey": {"a"}, "Parameters.member.1.ParameterValue": {"1"}, "Parameters.member.2.ParameterKey": {"b"}, "Parameters.member.2.ParameterValue": {"2"},
			"Tags.member.1.Key": {"owner"}, "Tags.member.1.Value": {"acme"}, "Capabilities.member.1": {"CAPABILITY_IAM"}}))
		Expect(fake.actions()).To(Equal([]string{"DescribeStacks", "CreateChangeSet", "DescribeChangeSet"}))
	})

	It("reads every page of the changes, and says what is replaced", func(ctx SpecContext) {
		fake.answers["DescribeStacks"] = []string{stackIs("CREATE_COMPLETE")}
		fake.answers["DescribeChangeSet"] = []string{
			changeSetIs("CREATE_COMPLETE", "", `<NextToken>n</NextToken><Changes>`+change("Modify", "Key", "AWS::KMS::Key", "True")+`</Changes>`),
			changeSetIs("CREATE_COMPLETE", "", `<Changes>`+change("Remove", "Role", "AWS::IAM::Role", "")+`</Changes>`)}
		plan, err := client.Plan(ctx, template)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.New).To(BeFalse())
		Expect(plan.Changes).To(Equal([]cloudaws.StackChange{{Action: "Modify", LogicalID: "Key", Type: "AWS::KMS::Key", Replacement: "True"}, {Action: "Remove", LogicalID: "Role", Type: "AWS::IAM::Role"}}))
		Expect(fake.asked[1].Get("ChangeSetType")).To(Equal("UPDATE"))
		Expect(fake.asked[3].Get("NextToken")).To(Equal("n"))
	})

	It("does nothing for a stack that is as the template says", func(ctx SpecContext) {
		fake.answers["DescribeStacks"] = []string{stackIs("UPDATE_COMPLETE")}
		fake.answers["DescribeChangeSet"] = []string{changeSetIs("FAILED", "The submitted information didn't contain changes. Submit different information to create a change set.", "")}
		plan, err := client.Plan(ctx, template)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Changes).To(BeEmpty())
		stack, err := client.Apply(ctx, plan)
		Expect(err).NotTo(HaveOccurred())
		Expect(stack.Outputs).To(Equal(map[string]string{"Key": "arn:key"}))
		Expect(client.Discard(ctx, plan)).To(Succeed())
		Expect(fake.actions()).To(Equal([]string{"DescribeStacks", "CreateChangeSet", "DescribeChangeSet", "DeleteChangeSet", "DescribeStacks"}))
	})

	It("cleans up after a plan that AWS refuses, and says why", func(ctx SpecContext) {
		fake.answers["DescribeStacks"] = []string{noStack, stackIs("REVIEW_IN_PROGRESS")}
		fake.answers["DescribeChangeSet"] = []string{changeSetIs("FAILED", "Unresolved resource dependencies", "")}
		_, err := client.Plan(ctx, template)
		Expect(err).To(MatchError(ContainSubstring("Unresolved resource dependencies")))
		Expect(fake.actions()).To(Equal([]string{"DescribeStacks", "CreateChangeSet", "DescribeChangeSet", "DeleteChangeSet", "DescribeStacks", "DeleteStack"}))
	})

	DescribeTable("does not plan for a stack that cannot be changed", func(ctx SpecContext, status, why string) {
		fake.answers["DescribeStacks"] = []string{stackIs(status)}
		_, err := client.Plan(ctx, template)
		Expect(err).To(MatchError(ContainSubstring(why)))
		Expect(fake.actions()).To(Equal([]string{"DescribeStacks"}))
	},
		Entry("never made", "ROLLBACK_COMPLETE", "delete it"),
		Entry("changing", "UPDATE_IN_PROGRESS", "UPDATE_IN_PROGRESS"),
	)

	It("refuses a template that is missing or too large before asking", func(ctx SpecContext) {
		for _, body := range []string{"", strings.Repeat("x", 51201)} {
			template.Body = body
			_, err := client.Plan(ctx, template)
			Expect(err).To(HaveOccurred())
		}
		Expect(fake.asked).To(BeEmpty())
	})

	It("applies a plan, and waits for its own end and not that of an earlier change", func(ctx SpecContext) {
		plan, err := client.Plan(ctx, template)
		Expect(err).NotTo(HaveOccurred())
		older := stackEvent("older", stackID, "vault", "UPDATE_COMPLETE", "")
		fake.answers["DescribeStackEvents"] = []string{
			stackEvents(older),
			stackEvents(stackEvent("$TOKEN", "k", "Key", "CREATE_COMPLETE", ""), older),
			stackEvents(stackEvent("$TOKEN", stackID, "vault", "CREATE_COMPLETE", ""), stackEvent("$TOKEN", "k", "Key", "CREATE_COMPLETE", ""), older)}
		fake.answers["DescribeStacks"] = []string{stackIs("CREATE_COMPLETE")}
		stack, err := client.Apply(ctx, plan)
		Expect(err).NotTo(HaveOccurred())
		Expect(stack).To(Equal(&cloudaws.Stack{ID: stackID, Name: "vault", Status: "CREATE_COMPLETE", Outputs: map[string]string{"Key": "arn:key"}}))
		execute := fake.asked[4]
		Expect(execute.Get("ChangeSetName")).To(Equal(changeSetID))
		Expect([]string{execute.Get("DisableRollback"), execute.Get("RetainExceptOnCreate")}).To(Equal([]string{"false", "true"}))
	}, NodeTimeout(time.Minute))

	It("says which resource failed first, and not those that were cancelled for it", func(ctx SpecContext) {
		plan, err := client.Plan(ctx, template)
		Expect(err).NotTo(HaveOccurred())
		fake.answers["DescribeStackEvents"] = []string{stackEvents(
			stackEvent("$TOKEN", stackID, "vault", "ROLLBACK_COMPLETE", ""),
			stackEvent("$TOKEN", "", "Role", "CREATE_FAILED", "Resource creation cancelled"),
			stackEvent("$TOKEN", "", "Bucket", "CREATE_FAILED", "logs already exists"))}
		_, err = client.Apply(ctx, plan)
		Expect(err).To(MatchError(And(ContainSubstring("ROLLBACK_COMPLETE"), ContainSubstring("Bucket"), ContainSubstring("logs already exists"), Not(ContainSubstring("cancelled")))))
	}, NodeTimeout(time.Minute))

	It("does not take a cleanup that goes on for the end", func(ctx SpecContext) {
		fake.answers["DescribeStacks"] = []string{stackIs("CREATE_COMPLETE")}
		plan, err := client.Plan(ctx, template)
		Expect(err).NotTo(HaveOccurred())
		cleaning := stackEvent("$TOKEN", stackID, "vault", "UPDATE_COMPLETE_CLEANUP_IN_PROGRESS", "")
		fake.answers["DescribeStackEvents"] = []string{stackEvents(cleaning), stackEvents(stackEvent("$TOKEN", stackID, "vault", "UPDATE_COMPLETE", ""), cleaning)}
		_, err = client.Apply(ctx, plan)
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.answers["DescribeStackEvents"]).To(HaveLen(1))
	}, NodeTimeout(time.Minute))

	It("discards a plan with the empty stack that it made, unless somebody used it", func(ctx SpecContext) {
		for status, want := range map[string]bool{"REVIEW_IN_PROGRESS": true, "CREATE_IN_PROGRESS": false} {
			fake.answers["DescribeStacks"] = []string{noStack}
			plan, err := client.Plan(ctx, template)
			Expect(err).NotTo(HaveOccurred())
			fake.answers["DescribeStacks"], fake.asked = []string{stackIs(status)}, nil
			Expect(client.Discard(ctx, plan)).To(Succeed())
			Expect(fake.actions()[:2]).To(Equal([]string{"DeleteChangeSet", "DescribeStacks"}))
			Expect(fake.actions()[2:]).To(HaveLen(map[bool]int{true: 1}[want]))
		}
	})

	It("deletes a stack, and one that is not there", func(ctx SpecContext) {
		Expect(client.DeleteStack(ctx, "vault")).To(Succeed())
		Expect(fake.actions()).To(Equal([]string{"DescribeStacks"}))
		fake.answers["DescribeStacks"] = []string{stackIs("CREATE_COMPLETE")}
		fake.answers["DescribeStackEvents"] = []string{stackEvents(stackEvent("$TOKEN", stackID, "vault", "DELETE_COMPLETE", ""))}
		Expect(client.DeleteStack(ctx, "vault")).To(Succeed())
		Expect(fake.asked[2].Get("StackName")).To(Equal(stackID))
	})
})

var _ = Describe("IAM's outbound federation", func() {
	const issuer = "https://1234.tokens.sts.global.api.aws"
	federation := func(answers map[string][]string) (*cloudaws.IAM, *[]string) {
		asked := &[]string{}
		session, _ := fakeAWS(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			action := readForm(r).Get("Action")
			*asked = append(*asked, action)
			answer := answers[action][0]
			answers[action] = answers[action][1:]
			if strings.Contains(answer, "<Error>") {
				w.WriteHeader(http.StatusConflict)
			}
			_, _ = w.Write([]byte(answer))
		})
		return session.IAM(), asked
	}
	refused := func(code string) string {
		return `<ErrorResponse><Error><Code>` + code + `</Code><Message>m</Message></Error></ErrorResponse>`
	}
	const info = `<R><GetOutboundWebIdentityFederationInfoResult><IssuerIdentifier>` + issuer + `</IssuerIdentifier><JwtVendingEnabled>true</JwtVendingEnabled></GetOutboundWebIdentityFederationInfoResult></R>`

	It("reads the account's issuer, which is empty while it is off", func(ctx SpecContext) {
		client, _ := federation(map[string][]string{"GetOutboundWebIdentityFederationInfo": {info, refused("FeatureDisabled")}})
		Expect(client.OutboundIssuer(ctx)).To(Equal(issuer))
		Expect(client.OutboundIssuer(ctx)).To(BeEmpty())
	})

	It("turns it on, also when it is on", func(ctx SpecContext) {
		client, asked := federation(map[string][]string{
			"EnableOutboundWebIdentityFederation":  {`<R><EnableOutboundWebIdentityFederationResult><IssuerIdentifier>` + issuer + `</IssuerIdentifier></EnableOutboundWebIdentityFederationResult></R>`, refused("FeatureEnabled")},
			"GetOutboundWebIdentityFederationInfo": {info}})
		Expect(client.EnableOutboundIssuer(ctx)).To(Equal(issuer))
		Expect(client.EnableOutboundIssuer(ctx)).To(Equal(issuer))
		Expect(*asked).To(HaveLen(3))
	})
})
