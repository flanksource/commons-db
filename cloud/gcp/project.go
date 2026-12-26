package gcp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const (
	resourceManagerDefaultRoot = "https://cloudresourcemanager.googleapis.com"
	resourceManagerAPIPath     = "/v3"

	serviceUsageDefaultRoot = "https://serviceusage.googleapis.com"
	serviceUsageAPIPath     = "/v1"

	// maxEnable is the most services that one request can enable.
	maxEnable = 20
)

// ProjectsClient talks to the Cloud Resource Manager REST API.
type ProjectsClient struct{ *api }

// NewProjectsClient builds a Resource Manager client.
func NewProjectsClient(opts Options) (*ProjectsClient, error) {
	client, err := newInstallAPI(opts, resourceManagerDefaultRoot, resourceManagerAPIPath)
	if err != nil {
		return nil, err
	}
	return &ProjectsClient{api: client}, nil
}

// Project is a Google Cloud project.
type Project struct {
	// Name is projects/<number>.
	Name        string `json:"name"`
	ProjectID   string `json:"projectId"`
	DisplayName string `json:"displayName"`
	State       string `json:"state"`
}

// Number is the project's number, which workload identity names are made of.
func (p Project) Number() string { return strings.TrimPrefix(p.Name, "projects/") }

// GetProject reads a project by ID or number.
func (c *ProjectsClient) GetProject(ctx context.Context, project string) (*Project, error) {
	address, err := c.address(project)
	if err != nil {
		return nil, err
	}
	var out Project
	if err := c.do(ctx, call{Method: http.MethodGet, URL: address, Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetPolicy reads who has which role on a project.
func (c *ProjectsClient) GetPolicy(ctx context.Context, project string) (*Policy, error) {
	address, err := c.address(project)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"options": map[string]int{"requestedPolicyVersion": policyVersion}}
	var out Policy
	if err := c.do(ctx, call{Method: http.MethodPost, URL: address + ":getIamPolicy", Body: body, Out: &out}); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetPolicy replaces who has which role on a project. It fails with a conflict
// when somebody changed the policy since it was read.
func (c *ProjectsClient) SetPolicy(ctx context.Context, project string, policy Policy) error {
	address, err := c.address(project)
	if err != nil {
		return err
	}
	return c.setPolicy(ctx, address, policy)
}

func (a *api) address(project string) (string, error) {
	if project == "" {
		return "", fmt.Errorf("gcp: a project is required")
	}
	return a.base + "/projects/" + url.PathEscape(project), nil
}

// ServicesClient talks to the Service Usage REST API.
type ServicesClient struct{ *api }

// NewServicesClient builds a Service Usage client.
func NewServicesClient(opts Options) (*ServicesClient, error) {
	client, err := newInstallAPI(opts, serviceUsageDefaultRoot, serviceUsageAPIPath)
	if err != nil {
		return nil, err
	}
	return &ServicesClient{api: client}, nil
}

// Enable turns on APIs such as iam.googleapis.com in a project, all or none of
// them. Those that are on stay on.
func (c *ServicesClient) Enable(ctx context.Context, project string, services ...string) (*Operation, error) {
	if len(services) == 0 || len(services) > maxEnable {
		return nil, fmt.Errorf("gcp: can enable 1 to %d services at once, got %d", maxEnable, len(services))
	}
	address, err := c.address(project)
	if err != nil {
		return nil, err
	}
	return c.start(ctx, call{Method: http.MethodPost, URL: address + "/services:batchEnable", Body: map[string][]string{"serviceIds": services}})
}
