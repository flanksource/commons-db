package aws

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// PodIdentityService is the principal, of kind Service, that a role must trust
// with sts:AssumeRole and sts:TagSession before pods can have it.
const PodIdentityService = "pods.eks.amazonaws.com"

// PodIdentity gives the pods of a Kubernetes service account a role. The cluster
// needs the eks-pod-identity-agent add-on.
type PodIdentity struct {
	// ID is set by EKS.
	ID             string `json:"associationId,omitempty"`
	Namespace      string `json:"namespace"`
	ServiceAccount string `json:"serviceAccount"`
	// RoleARN is empty in a list.
	RoleARN string `json:"roleArn,omitempty"`
}

// CreatePodIdentity gives a service account its role. One that has a role is an
// error satisfying IsAlreadyExists.
func (c *EKS) CreatePodIdentity(ctx context.Context, cluster string, identity PodIdentity) (*PodIdentity, error) {
	if identity.Namespace == "" || identity.ServiceAccount == "" || identity.RoleARN == "" {
		return nil, fmt.Errorf("aws eks CreatePodIdentityAssociation: want a namespace, a service account and a role, got %+v", identity)
	}
	identity.ID = ""
	var out struct {
		Association PodIdentity `json:"association"`
	}
	err := c.svc.do(ctx, call{Operation: "CreatePodIdentityAssociation", Method: http.MethodPost, Path: podIdentityPath(cluster),
		Header: map[string]string{"Content-Type": "application/json"}, Body: identity}, &out, decodeJSON)
	if err != nil {
		return nil, err
	}
	return &out.Association, nil
}

// FindPodIdentity returns the association of a service account, or nil. It has no
// RoleARN.
func (c *EKS) FindPodIdentity(ctx context.Context, cluster, namespace, serviceAccount string) (*PodIdentity, error) {
	var out struct {
		Associations []PodIdentity `json:"associations"`
	}
	err := c.svc.do(ctx, call{Operation: "ListPodIdentityAssociations", Method: http.MethodGet, Path: podIdentityPath(cluster),
		Query: url.Values{"namespace": {namespace}, "serviceAccount": {serviceAccount}}}, &out, decodeJSON)
	if err != nil || len(out.Associations) == 0 {
		return nil, err
	}
	return &out.Associations[0], nil
}

// DeletePodIdentity takes a role away from a service account. Pods keep the
// credentials that they have until those expire.
func (c *EKS) DeletePodIdentity(ctx context.Context, cluster, id string) error {
	return c.svc.do(ctx, call{Operation: "DeletePodIdentityAssociation", Method: http.MethodDelete, Path: podIdentityPath(cluster, id)}, nil, nil)
}

func podIdentityPath(cluster string, rest ...string) string {
	return escapePath(append([]string{"clusters", cluster, "pod-identity-associations"}, rest...)...)
}
