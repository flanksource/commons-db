package gcp

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"time"
)

// Operation is a change that Google makes in the background.
type Operation struct {
	Name  string `json:"name"`
	Done  bool   `json:"done"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

var operationName = regexp.MustCompile(`^([A-Za-z0-9_~-][A-Za-z0-9_.~-]*/)*operations/[A-Za-z0-9_~-][A-Za-z0-9_.~-]*$`)

const (
	operationFirstDelay = 200 * time.Millisecond
	operationMaxDelay   = 5 * time.Second
)

func (a *api) start(ctx context.Context, c call) (*Operation, error) {
	var operation Operation
	c.Out = &operation
	if err := a.do(ctx, c); err != nil {
		return nil, err
	}
	return &operation, nil
}

// Wait returns once an operation of this client has succeeded, or an error when
// it failed or ctx is over.
func (c *IAMClient) Wait(ctx context.Context, operation *Operation) error {
	return c.wait(ctx, operation)
}

// Wait is IAMClient's, for services that are being enabled.
func (c *ServicesClient) Wait(ctx context.Context, operation *Operation) error {
	return c.wait(ctx, operation)
}

func (a *api) wait(ctx context.Context, operation *Operation) error {
	for delay := operationFirstDelay; !operation.Done; delay = min(delay*2, operationMaxDelay) {
		if !operationName.MatchString(operation.Name) {
			return fmt.Errorf("gcp: invalid operation name %q", operation.Name)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("gcp: waiting for %s: %w", operation.Name, ctx.Err())
		case <-time.After(delay):
		}
		var next Operation
		if err := a.do(ctx, call{Method: http.MethodGet, URL: a.base + "/" + operation.Name, Out: &next}); err != nil {
			return err
		}
		next.Name = operation.Name
		operation = &next
	}
	if operation.Error != nil {
		return fmt.Errorf("gcp: %s failed with code %d: %s", operation.Name, operation.Error.Code, operation.Error.Message)
	}
	return nil
}
