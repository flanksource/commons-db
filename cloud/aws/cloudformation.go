package aws

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	cloudFormationAPIVersion = "2010-05-15"

	// maxTemplateBody is the most that a request can have. A larger one has to be in S3.
	maxTemplateBody = 51200

	stackFirstDelay = 500 * time.Millisecond
	stackMaxDelay   = 10 * time.Second

	stackReview = "REVIEW_IN_PROGRESS"
)

// Capabilities that a StackTemplate has to acknowledge.
const (
	CapabilityIAM      = "CAPABILITY_IAM"
	CapabilityNamedIAM = "CAPABILITY_NAMED_IAM"
)

// CloudFormation is the CloudFormation client (query protocol). It changes a stack
// only by a plan, so that somebody can read what will happen first.
type CloudFormation struct{ svc *service }

// CloudFormation returns the CloudFormation client.
func (s *Session) CloudFormation() *CloudFormation {
	return &CloudFormation{svc: s.newService(ServiceCloudFormation, "cloudformation", "cloudformation")}
}

// Stack is what one template made.
type Stack struct {
	ID           string
	Name         string
	Status       string
	StatusReason string
	Outputs      map[string]string
}

// GetStack reads a stack by name or ID. One that was deleted is found only by ID.
func (c *CloudFormation) GetStack(ctx context.Context, name string) (*Stack, error) {
	var out struct {
		Stacks []struct {
			ID      string `xml:"StackId"`
			Name    string `xml:"StackName"`
			Status  string `xml:"StackStatus"`
			Reason  string `xml:"StackStatusReason"`
			Outputs []struct {
				Key   string `xml:"OutputKey"`
				Value string `xml:"OutputValue"`
			} `xml:"Outputs>member"`
		} `xml:"DescribeStacksResult>Stacks>member"`
	}
	if err := c.query(ctx, "DescribeStacks", url.Values{"StackName": {name}}, &out); err != nil {
		return nil, err
	}
	if len(out.Stacks) != 1 {
		return nil, fmt.Errorf("aws cloudformation DescribeStacks: want one stack %s, got %d", name, len(out.Stacks))
	}
	found := out.Stacks[0]
	stack := &Stack{ID: found.ID, Name: found.Name, Status: found.Status, StatusReason: found.Reason, Outputs: map[string]string{}}
	for _, output := range found.Outputs {
		stack.Outputs[output.Key] = output.Value
	}
	return stack, nil
}

// StackTemplate is what a stack should be.
type StackTemplate struct {
	Name string
	// Body is the template in YAML or JSON, of at most 51,200 bytes.
	Body         string
	Parameters   map[string]string
	Tags         Tags
	Capabilities []string
}

// StackChange is what a plan does to one resource.
type StackChange struct {
	// Action is Add, Modify, Remove, Import or Dynamic.
	Action     string `xml:"Action"`
	LogicalID  string `xml:"LogicalResourceId"`
	PhysicalID string `xml:"PhysicalResourceId"`
	Type       string `xml:"ResourceType"`
	// Replacement is True or Conditional when a new resource takes the old one's place.
	Replacement string `xml:"Replacement"`
}

// StackPlan is a change set that AWS worked out, and has not carried out.
type StackPlan struct {
	StackID string
	// ChangeSetID is empty when there is nothing to change.
	ChangeSetID string
	// New is whether the plan made the stack, which is empty until it is applied.
	New     bool
	Changes []StackChange
}

// Plan has AWS work out what a template would change. For a stack that is not there,
// AWS makes an empty one, which Discard removes. A plan without changes needs neither
// Apply nor Discard.
func (c *CloudFormation) Plan(ctx context.Context, template StackTemplate) (*StackPlan, error) {
	if template.Name == "" || template.Body == "" || len(template.Body) > maxTemplateBody {
		return nil, fmt.Errorf("aws cloudformation: a stack needs a name and a template of at most %d bytes, got %q and %d bytes", maxTemplateBody, template.Name, len(template.Body))
	}
	stack, err := c.GetStack(ctx, template.Name)
	if err != nil && !IsNotFound(err) {
		return nil, err
	}
	kind := "CREATE"
	if err == nil && stack.Status != stackReview {
		if kind = "UPDATE"; stack.Status == "ROLLBACK_COMPLETE" {
			return nil, fmt.Errorf("aws cloudformation: stack %s was never made (ROLLBACK_COMPLETE): delete it first", template.Name)
		}
		if !stackEnded(stack.Status) {
			return nil, fmt.Errorf("aws cloudformation: stack %s is changing (%s)", template.Name, stack.Status)
		}
	}
	params := template.params()
	params.Set("ChangeSetType", kind)
	params.Set("ChangeSetName", "commons-db-"+uuid.NewString())
	// AWS takes requests with the same token for one, so they can be repeated.
	params.Set("ClientToken", uuid.NewString())
	var out struct {
		ID      string `xml:"CreateChangeSetResult>Id"`
		StackID string `xml:"CreateChangeSetResult>StackId"`
	}
	if err := c.query(ctx, "CreateChangeSet", params, &out); err != nil {
		return nil, err
	}
	plan := &StackPlan{StackID: out.StackID, ChangeSetID: out.ID, New: kind == "CREATE"}
	unchanged, err := c.awaitPlan(ctx, plan)
	if err == nil && !unchanged {
		return plan, nil
	}
	discarded := c.Discard(context.WithoutCancel(ctx), plan)
	if err := errors.Join(err, discarded); err != nil {
		return nil, err
	}
	plan.ChangeSetID = ""
	return plan, nil
}

func (t StackTemplate) params() url.Values {
	params := url.Values{"StackName": {t.Name}, "TemplateBody": {t.Body}}
	for i, key := range slices.Sorted(maps.Keys(t.Parameters)) {
		params.Set(fmt.Sprintf("Parameters.member.%d.ParameterKey", i+1), key)
		params.Set(fmt.Sprintf("Parameters.member.%d.ParameterValue", i+1), t.Parameters[key])
	}
	for i, tag := range t.Tags {
		params.Set(fmt.Sprintf("Tags.member.%d.Key", i+1), tag.Key)
		params.Set(fmt.Sprintf("Tags.member.%d.Value", i+1), tag.Value)
	}
	for i, capability := range t.Capabilities {
		params.Set(fmt.Sprintf("Capabilities.member.%d", i+1), capability)
	}
	return params
}

// awaitPlan fills in the changes once AWS has worked them out, and reports whether
// there are none.
func (c *CloudFormation) awaitPlan(ctx context.Context, plan *StackPlan) (unchanged bool, err error) {
	params := url.Values{"ChangeSetName": {plan.ChangeSetID}}
	for delay := stackFirstDelay; ; {
		var out struct {
			Status  string        `xml:"DescribeChangeSetResult>Status"`
			Reason  string        `xml:"DescribeChangeSetResult>StatusReason"`
			Next    string        `xml:"DescribeChangeSetResult>NextToken"`
			Changes []StackChange `xml:"DescribeChangeSetResult>Changes>member>ResourceChange"`
		}
		if err := c.query(ctx, "DescribeChangeSet", params, &out); err != nil {
			return false, err
		}
		switch out.Status {
		case "CREATE_COMPLETE":
			if plan.Changes = append(plan.Changes, out.Changes...); out.Next == "" {
				return false, nil
			}
			params.Set("NextToken", out.Next)
			continue
		case "CREATE_PENDING", "CREATE_IN_PROGRESS":
		default:
			// AWS says so only in the reason.
			if strings.Contains(out.Reason, "didn't contain changes") || strings.Contains(out.Reason, "No updates are to be performed") {
				return true, nil
			}
			return false, fmt.Errorf("aws cloudformation: the change set ended as %s: %s", out.Status, out.Reason)
		}
		if delay, err = pause(ctx, delay); err != nil {
			return false, fmt.Errorf("aws cloudformation: waiting for a change set: %w", err)
		}
	}
}

// Apply carries out a plan, and waits for the end. When a resource fails, AWS undoes
// the rest, and the error says which failed first.
func (c *CloudFormation) Apply(ctx context.Context, plan *StackPlan) (*Stack, error) {
	if plan.ChangeSetID != "" {
		token := uuid.NewString()
		if err := c.query(ctx, "ExecuteChangeSet", url.Values{"ChangeSetName": {plan.ChangeSetID}, "ClientRequestToken": {token},
			// Without this, a new resource that outlives its stack stays after a failure.
			"DisableRollback": {"false"}, "RetainExceptOnCreate": {"true"}}, nil); err != nil {
			return nil, err
		}
		if err := c.await(ctx, plan.StackID, token, "CREATE_COMPLETE", "UPDATE_COMPLETE"); err != nil {
			return nil, err
		}
	}
	return c.GetStack(ctx, plan.StackID)
}

// Discard forgets a plan. It also deletes the stack that the plan made, if that is
// still empty.
func (c *CloudFormation) Discard(ctx context.Context, plan *StackPlan) error {
	if plan.ChangeSetID == "" {
		return nil
	}
	if err := c.query(ctx, "DeleteChangeSet", url.Values{"ChangeSetName": {plan.ChangeSetID}}, nil); err != nil && !IsNotFound(err) {
		return err
	}
	if !plan.New {
		return nil
	}
	stack, err := c.GetStack(ctx, plan.StackID)
	if IsNotFound(err) || err == nil && stack.Status != stackReview {
		return nil
	}
	if err != nil {
		return err
	}
	return c.query(ctx, "DeleteStack", url.Values{"StackName": {plan.StackID}, "ClientRequestToken": {uuid.NewString()}}, nil)
}

// DeleteStack deletes a stack with its resources, except those that its template
// keeps, and waits for the end. It succeeds when there is no such stack.
func (c *CloudFormation) DeleteStack(ctx context.Context, name string) error {
	stack, err := c.GetStack(ctx, name)
	if IsNotFound(err) || err == nil && stack.Status == "DELETE_COMPLETE" {
		return nil
	}
	if err != nil {
		return err
	}
	token := uuid.NewString()
	if err := c.query(ctx, "DeleteStack", url.Values{"StackName": {stack.ID}, "ClientRequestToken": {token}}, nil); err != nil {
		return err
	}
	return c.await(ctx, stack.ID, token, "DELETE_COMPLETE")
}

func stackEnded(status string) bool { return !strings.HasSuffix(status, "_IN_PROGRESS") }

// stackEvent is what happened to a stack or to one of its resources.
type stackEvent struct {
	Token      string `xml:"ClientRequestToken"`
	PhysicalID string `xml:"PhysicalResourceId"`
	LogicalID  string `xml:"LogicalResourceId"`
	Type       string `xml:"ResourceType"`
	Status     string `xml:"ResourceStatus"`
	Reason     string `xml:"ResourceStatusReason"`
}

// await waits until what a request with a token began is over. It goes by the events
// and not by the stack's status, which can still be that of an earlier change.
func (c *CloudFormation) await(ctx context.Context, stackID, token string, wanted ...string) error {
	for delay := stackFirstDelay; ; {
		events, err := c.events(ctx, stackID, token)
		if err != nil {
			return err
		}
		for _, event := range events {
			if event.PhysicalID != stackID || !stackEnded(event.Status) {
				continue
			}
			if slices.Contains(wanted, event.Status) {
				return nil
			}
			return fmt.Errorf("aws cloudformation: stack %s ended as %s: %s", stackID, event.Status, firstFailure(events))
		}
		if delay, err = pause(ctx, delay); err != nil {
			return fmt.Errorf("aws cloudformation: waiting for stack %s: %w", stackID, err)
		}
	}
}

// events are those of one request, the latest first.
func (c *CloudFormation) events(ctx context.Context, stackID, token string) (mine []stackEvent, err error) {
	params := url.Values{"StackName": {stackID}}
	for {
		var out struct {
			Events []stackEvent `xml:"DescribeStackEventsResult>StackEvents>member"`
			Next   string       `xml:"DescribeStackEventsResult>NextToken"`
		}
		if err := c.query(ctx, "DescribeStackEvents", params, &out); err != nil {
			return nil, err
		}
		for _, event := range out.Events {
			if event.Token == token {
				mine = append(mine, event)
			}
		}
		// What is older than its first event is not of this request.
		if out.Next == "" || len(mine) > 0 && out.Events[len(out.Events)-1].Token != token {
			return mine, nil
		}
		params.Set("NextToken", out.Next)
	}
}

// firstFailure is why a change failed. The rest is cancelled for it.
func firstFailure(events []stackEvent) string {
	for _, event := range slices.Backward(events) {
		if strings.HasSuffix(event.Status, "_FAILED") && !strings.Contains(event.Reason, "cancelled") {
			return fmt.Sprintf("%s (%s) %s: %s", event.LogicalID, event.Type, event.Status, event.Reason)
		}
	}
	return "AWS gave no reason"
}

// pause waits, and returns how long to wait the next time.
func pause(ctx context.Context, delay time.Duration) (time.Duration, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-time.After(delay):
		return min(delay*2, stackMaxDelay), nil
	}
}

func (c *CloudFormation) query(ctx context.Context, operation string, params url.Values, out any) error {
	return c.svc.queryCall(ctx, cloudFormationAPIVersion, operation, params, out)
}
