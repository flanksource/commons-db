package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/flanksource/commons-db/cloud/internal/endpoint"
)

const deploymentsAPIVersion = "2025-04-01"

var deploymentName = regexp.MustCompile(`^[A-Za-z0-9_()-][A-Za-z0-9_.()-]{0,63}$`)

// Deployment is a template with its parameters. Azure adds and updates what the
// template has, and leaves everything else alone.
type Deployment struct {
	Name string
	// ResourceGroup must exist. Without one, the template is for the subscription.
	ResourceGroup string
	// Location is where Azure keeps the record of a deployment to the subscription.
	Location string
	// Template is in JSON: see CompileBicep.
	Template   json.RawMessage
	Parameters map[string]any
}

// DeploymentResult is what a deployment ended with.
type DeploymentResult struct {
	ID      string
	Outputs map[string]any
}

// TemplateChange is what a deployment would do to one resource.
type TemplateChange struct {
	ResourceID string `json:"resourceId"`
	// Type is Create, Delete, Ignore, Deploy, NoChange, Modify or Unsupported.
	Type string `json:"changeType"`
	// Delta is what changes in a resource that is there.
	Delta []PropertyChange `json:"delta"`
}

// PropertyChange is a change inside a resource.
type PropertyChange struct {
	Path string `json:"path"`
	// Type is Create, Delete, Modify, Array or NoEffect.
	Type     string           `json:"propertyChangeType"`
	Before   any              `json:"before"`
	After    any              `json:"after"`
	Children []PropertyChange `json:"children"`
}

// request is where a deployment goes and what is sent there.
func (c *ResourceManagerClient) request(d Deployment) (string, map[string]any, error) {
	if !deploymentName.MatchString(d.Name) {
		return "", nil, fmt.Errorf("azure: invalid deployment name %q", d.Name)
	}
	if !json.Valid(d.Template) {
		return "", nil, fmt.Errorf("azure: the template of deployment %s is not JSON: compile Bicep first", d.Name)
	}
	parameters := map[string]any{}
	for name, value := range d.Parameters {
		parameters[name] = map[string]any{"value": value}
	}
	body := map[string]any{"properties": map[string]any{"mode": "Incremental", "template": d.Template, "parameters": parameters}}
	scope := c.subscription
	if d.ResourceGroup != "" {
		scope = c.group(d.ResourceGroup)
	} else {
		if d.Location == "" {
			return "", nil, fmt.Errorf("azure: deployment %s to the subscription needs a location", d.Name)
		}
		body["location"] = d.Location
	}
	return scope + "/providers/Microsoft.Resources/deployments/" + url.PathEscape(d.Name), body, nil
}

type deploymentState struct {
	ID         string `json:"id"`
	Properties struct {
		State   string `json:"provisioningState"`
		Outputs map[string]struct {
			Value any `json:"value"`
		} `json:"outputs"`
		Error *ErrorDetail `json:"error"`
	} `json:"properties"`
}

// Deploy carries out a deployment, and waits for the end. Azure does not undo what it
// made before a failure. Deploying again continues from there.
func (c *ResourceManagerClient) Deploy(ctx context.Context, deployment Deployment) (*DeploymentResult, error) {
	id, body, err := c.request(deployment)
	if err != nil {
		return nil, err
	}
	next := resource{method: http.MethodPut, id: id, version: deploymentsAPIVersion, in: body}
	for delay := provisioningFirstDelay; ; delay = min(delay*2, provisioningMaxDelay) {
		var out deploymentState
		next.out = &out
		if err := c.do(ctx, next); err != nil {
			return nil, err
		}
		switch out.Properties.State {
		case "Succeeded":
			result := &DeploymentResult{ID: out.ID, Outputs: map[string]any{}}
			for name, output := range out.Properties.Outputs {
				result.Outputs[name] = output.Value
			}
			return result, nil
		case "Failed", "Canceled":
			return nil, fmt.Errorf("azure: deployment %s ended as %s: %w", deployment.Name, out.Properties.State, out.Properties.Error.asError())
		}
		if err := sleep(ctx, delay); err != nil {
			return nil, fmt.Errorf("azure: waiting for deployment %s, which is %s: %w", deployment.Name, out.Properties.State, err)
		}
		next = resource{method: http.MethodGet, id: id, version: deploymentsAPIVersion}
	}
}

func (d *ErrorDetail) asError() error {
	if d == nil {
		return errors.New("Azure gave no reason") //nolint:staticcheck // a name
	}
	return errors.New(d.Code + ": " + d.describe())
}

func sleep(ctx context.Context, delay time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return nil
	}
}

// WhatIf has Azure work out what a deployment would change, and changes nothing.
func (c *ResourceManagerClient) WhatIf(ctx context.Context, deployment Deployment) ([]TemplateChange, error) {
	id, body, err := c.request(deployment)
	if err != nil {
		return nil, err
	}
	req := c.client.R(ctx).Header("Accept", "application/json").Header("Content-Type", "application/json").QueryParam("api-version", deploymentsAPIVersion)
	resp, err := req.Post(c.root+id+"/whatIf", body)
	var result string
	for delay := provisioningFirstDelay; ; delay = min(delay*2, provisioningMaxDelay) {
		if err != nil {
			return nil, fmt.Errorf("azure: previewing deployment %s: %w", deployment.Name, endpoint.CleanError(err))
		}
		if resp.StatusCode != http.StatusAccepted {
			break
		}
		_ = resp.Body.Close()
		if location := resp.Header.Get("Location"); location != "" || result == "" {
			if !c.own(location) {
				return nil, fmt.Errorf("azure: previewing deployment %s: its result is at %q, which is not on %s", deployment.Name, endpoint.Redact(location), c.root)
			}
			result = location
		}
		if err := sleep(ctx, delay); err != nil {
			return nil, fmt.Errorf("azure: previewing deployment %s: %w", deployment.Name, err)
		}
		resp, err = c.client.R(ctx).Header("Accept", "application/json").Get(result)
	}
	defer func() { _ = resp.Body.Close() }()
	if !resp.IsOK() {
		return nil, newAPIError(resp)
	}
	var out struct {
		Status     string       `json:"status"`
		Error      *ErrorDetail `json:"error"`
		Properties struct {
			Changes []TemplateChange `json:"changes"`
		} `json:"properties"`
	}
	if err := resp.Into(&out); err != nil {
		return nil, fmt.Errorf("azure: previewing deployment %s: decoding response: %w", deployment.Name, err)
	}
	if out.Error != nil || out.Status != "Succeeded" {
		return nil, fmt.Errorf("azure: previewing deployment %s ended as %q: %w", deployment.Name, out.Status, out.Error.asError())
	}
	return out.Properties.Changes, nil
}

// own reports whether an address is of this Resource Manager, which can be sent the
// client's token.
func (c *ResourceManagerClient) own(address string) bool {
	root, err := url.Parse(c.root)
	if err != nil {
		return false
	}
	u, err := url.Parse(address)
	return err == nil && u.User == nil && u.Scheme == root.Scheme && u.Host == root.Host
}
