// Package s3replica replicates a record store to the bucket of a commons-db
// S3 connection, with the connection's own keys rather than the process's
// AWS environment.
package s3replica

import (
	"errors"
	"path"

	"github.com/benbjohnson/litestream"
	"github.com/benbjohnson/litestream/s3"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/recordstore/replica"
)

// New replicates to conn's bucket under conn.ObjectPath. Call conn.Populate
// first so its keys are resolved. A connection without keys falls back to
// the AWS default chain, such as the pod's IAM role.
//
// Litestream signs with static keys only, so a connection that assumes a role
// or carries a session token is refused rather than replicated with less
// than it asked for.
func New(conn connection.S3Connection, options replica.Options) (*replica.LitestreamReplicator, error) {
	if conn.AssumeRole != "" {
		return nil, errors.New("s3 replica: assumeRole is not supported, Litestream signs with static keys only")
	}
	if !conn.SessionToken.IsEmpty() {
		return nil, errors.New("s3 replica: sessionToken is not supported, Litestream signs with static keys only")
	}
	if conn.Bucket == "" {
		return nil, errors.New("s3 replica: a bucket is required")
	}
	return replica.LitestreamClient(func(name string) (litestream.ReplicaClient, error) {
		client := s3.NewReplicaClient()
		client.Bucket = conn.Bucket
		client.Path = path.Join(conn.ObjectPath, name)
		client.AccessKeyID = conn.AccessKey.ValueStatic
		client.SecretAccessKey = conn.SecretKey.ValueStatic
		client.Region = conn.Region
		client.SkipVerify = conn.SkipTLSVerify
		client.ForcePathStyle = conn.UsePathStyle
		if conn.Endpoint != "" {
			// As Litestream's own ?endpoint=: a custom endpoint such as MinIO
			// gets a scheme if it lacks one and path-style addressing.
			client.Endpoint, _ = litestream.EnsureEndpointScheme(conn.Endpoint)
			client.ForcePathStyle = true
		}
		return client, nil
	}, options), nil
}
