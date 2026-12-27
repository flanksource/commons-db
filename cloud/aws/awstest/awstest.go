// Package awstest starts the ministack AWS emulator for integration specs.
//
// The emulator runs in Docker, possibly on a remote host, so callers must use
// the endpoint it reports rather than assuming localhost.
package awstest

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"

	"github.com/flanksource/commons/http/middlewares/awssigv4"
	"github.com/flanksource/deps/start"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
	"github.com/flanksource/commons-db/cloud/internal/endpoint"
)

const serviceName = "ministack"

// EndpointEnv names a ministack that is running already, such as
// http://127.0.0.1:4566, for hosts where the specs cannot start one.
const EndpointEnv = "COMMONS_DB_AWS_TEST_ENDPOINT"

// Emulator is a running ministack instance.
type Emulator struct {
	Endpoint  string
	Region    string
	AccessKey string
	SecretKey string

	instances map[string]*start.Instance
	forwarder *httptest.Server
}

// Start launches an ephemeral ministack, unless EndpointEnv names one. It is an
// error when Docker is unavailable; there is no fallback. Any instance that did
// start is stopped before the error is returned.
func Start(ctx context.Context) (*Emulator, error) {
	if address := os.Getenv(EndpointEnv); address != "" {
		emulator := &Emulator{Endpoint: address, Region: "us-east-1", AccessKey: "test", SecretKey: "test"}
		return emulator, emulator.forward()
	}
	// ministack keeps no data directory, so the spec defines no docker volume and
	// start rejects any volume mode for it.
	instances, err := start.StartServices(ctx, []start.ServiceRequest{{Name: serviceName}})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("start %s (Docker is required for AWS integration specs): %w", serviceName, err), start.StopServices(ctx, instances))
	}
	emulator, err := fromInstance(instances[serviceName])
	if err != nil {
		return nil, errors.Join(err, start.StopServices(ctx, instances))
	}
	if err := emulator.forward(); err != nil {
		return nil, errors.Join(err, start.StopServices(ctx, instances))
	}
	emulator.instances = instances
	return emulator, nil
}

func fromInstance(instance *start.Instance) (*Emulator, error) {
	if instance == nil {
		return nil, fmt.Errorf("%s did not report an instance", serviceName)
	}
	conn := instance.Connection
	e := &Emulator{Endpoint: conn.Properties["endpoint"], Region: conn.Properties["region"], AccessKey: conn.Username, SecretKey: conn.Password}
	if e.Endpoint == "" || e.Region == "" || e.AccessKey == "" || e.SecretKey == "" {
		return nil, fmt.Errorf("%s connection is missing endpoint, region or credentials: %+v", serviceName, conn.Properties)
	}
	return e, nil
}

// forward gives an emulator on another host an address on this one: the clients send
// no credentials over http to anywhere else.
func (e *Emulator) forward() error {
	if endpoint.Secure(e.Endpoint) {
		return nil
	}
	target, err := url.Parse(e.Endpoint)
	if err != nil || target.Host == "" {
		return fmt.Errorf("%s has an invalid endpoint %q", serviceName, e.Endpoint)
	}
	e.forwarder = httptest.NewServer(httputil.NewSingleHostReverseProxy(target))
	e.Endpoint = e.forwarder.URL
	return nil
}

// Stop stops the emulator, if Start launched it.
func (e *Emulator) Stop(ctx context.Context) error {
	if e.forwarder != nil {
		e.forwarder.Close()
	}
	if e.instances == nil {
		return nil
	}
	return start.StopServices(ctx, e.instances)
}

// SessionOptions are the options for a cloudaws.Session talking to the emulator.
func (e *Emulator) SessionOptions() cloudaws.SessionOptions {
	return cloudaws.SessionOptions{
		Region:   e.Region,
		Endpoint: e.Endpoint,
		ServiceEndpoints: map[string]string{
			cloudaws.ServiceSTS: e.Endpoint, cloudaws.ServiceKMS: e.Endpoint, cloudaws.ServiceEKS: e.Endpoint, cloudaws.ServiceIAM: e.Endpoint, cloudaws.ServiceEC2: e.Endpoint, cloudaws.ServiceCloudFormation: e.Endpoint,
		},
		Credentials: awssigv4.NewStaticCredentialsProvider(awssigv4.Credentials{
			AccessKeyID: e.AccessKey, SecretAccessKey: e.SecretKey,
		}),
	}
}
