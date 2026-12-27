package aws

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"

	"github.com/google/uuid"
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
	path, err := podIdentityPath(cluster)
	if err != nil {
		return nil, err
	}
	identity.ID = ""
	in := struct {
		PodIdentity
		// The same in every try, so that a repeated one gets the answer of the first.
		Token string `json:"clientRequestToken"`
	}{identity, uuid.NewString()}
	var out struct {
		Association PodIdentity `json:"association"`
	}
	err = c.svc.do(ctx, call{Operation: "CreatePodIdentityAssociation", Method: http.MethodPost, Path: path,
		Header: map[string]string{"Content-Type": "application/json"}, Body: in}, &out, decodeJSON)
	if err != nil {
		return nil, err
	}
	return &out.Association, nil
}

// FindPodIdentity returns the association of a service account, or nil. It has no
// RoleARN.
func (c *EKS) FindPodIdentity(ctx context.Context, cluster, namespace, serviceAccount string) (*PodIdentity, error) {
	path, err := podIdentityPath(cluster)
	if err != nil {
		return nil, err
	}
	var out struct {
		Associations []PodIdentity `json:"associations"`
	}
	err = c.svc.do(ctx, call{Operation: "ListPodIdentityAssociations", Method: http.MethodGet, Path: path,
		Query: url.Values{"namespace": {namespace}, "serviceAccount": {serviceAccount}}}, &out, decodeJSON)
	if err != nil || len(out.Associations) == 0 {
		return nil, err
	}
	return &out.Associations[0], nil
}

// DeletePodIdentity takes a role away from a service account. Pods keep the
// credentials that they have until those expire.
func (c *EKS) DeletePodIdentity(ctx context.Context, cluster, id string) error {
	path, err := podIdentityPath(cluster, id)
	if err != nil {
		return err
	}
	return c.svc.do(ctx, call{Operation: "DeletePodIdentityAssociation", Method: http.MethodDelete, Path: path}, nil, nil)
}

var eksName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// podIdentityPath is that of a cluster's associations, or of the one with an ID.
func podIdentityPath(cluster string, id ...string) (string, error) {
	for _, name := range append([]string{cluster}, id...) {
		if !eksName.MatchString(name) {
			return "", fmt.Errorf("aws eks: invalid name or ID %q", name)
		}
	}
	return escapePath(append([]string{"clusters", cluster, "pod-identity-associations"}, id...)...), nil
}
