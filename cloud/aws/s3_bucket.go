package aws

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

const s3Namespace = "http://s3.amazonaws.com/doc/2006-03-01/"

// CreateBucketOptions qualify a new bucket.
type CreateBucketOptions struct {
	// ObjectLock lets objects be kept from deletion (write once, read many). It turns
	// versioning on, and neither can be turned off again.
	ObjectLock bool
}

// CreateBucket creates a bucket in the session region. In us-east-1, creating one
// that the account has resets its ACL. An error can mean that it was created.
func (c *S3) CreateBucket(ctx context.Context, bucket string, options CreateBucketOptions) error {
	base, path := c.target(bucket, "")
	op := call{Operation: "CreateBucket", Method: http.MethodPut, BaseURL: base, Path: path, Header: map[string]string{}}
	if region := c.session.Region(); region != "us-east-1" {
		op.Body = `<CreateBucketConfiguration xmlns="` + s3Namespace + `"><LocationConstraint>` + region + `</LocationConstraint></CreateBucketConfiguration>`
	}
	if options.ObjectLock {
		op.Header["x-amz-bucket-object-lock-enabled"] = "true"
	}
	return c.once.do(ctx, op, nil, nil)
}

// checksumHeader has the SHA-256 of a body. S3 refuses what can be locked, or
// changes a bucket, without a checksum. MD5 would do too, but panics in FIPS mode.
const (
	checksumHeader          = "x-amz-checksum-sha256"
	checksumAlgorithmHeader = "x-amz-sdk-checksum-algorithm"
)

func checksum(body []byte) string {
	sum := sha256.Sum256(body)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// subresource names a setting of a bucket, or of one object if it has a key.
type subresource struct {
	S3ObjectRef
	name string
}

func (c *S3) putSetting(ctx context.Context, operation string, of subresource, in any) error {
	body, err := xml.Marshal(in)
	if err != nil {
		return fmt.Errorf("aws s3 %s: encoding request: %w", operation, err)
	}
	op := c.objectCall(operation, http.MethodPut, of.S3ObjectRef)
	op.Query, op.Body = url.Values{of.name: {""}}, body
	op.Header = map[string]string{"Content-Type": "application/xml", checksumHeader: checksum(body), checksumAlgorithmHeader: "SHA256"}
	if of.Key != "" {
		// It is for the newest version, and by the time of a retry that can be another.
		return c.once.do(ctx, op, nil, nil)
	}
	return c.svc.do(ctx, op, nil, nil)
}

func (c *S3) getSetting(ctx context.Context, operation string, of subresource, out any) error {
	op := c.objectCall(operation, http.MethodGet, of.S3ObjectRef)
	op.Query = url.Values{of.name: {""}}
	return c.svc.do(ctx, op, out, decodeXML)
}

// LockMode is how strictly a locked object is kept.
type LockMode string

const (
	// LockGovernance lets those with s3:BypassGovernanceRetention delete.
	LockGovernance LockMode = "GOVERNANCE"
	// LockCompliance lets nobody delete, the account's root user included, nor
	// shorten the time. Until it is over, only closing the account helps.
	LockCompliance LockMode = "COMPLIANCE"
)

func (m LockMode) validate() error {
	if m != LockGovernance && m != LockCompliance {
		return fmt.Errorf("aws s3: invalid lock mode %q", m)
	}
	return nil
}

// DefaultRetention is how long new objects of a bucket are kept: for Days or for
// Years, and not both.
type DefaultRetention struct {
	Mode  LockMode `xml:"Mode"`
	Days  int      `xml:"Days,omitempty"`
	Years int      `xml:"Years,omitempty"`
	// EventHold is set by others, and this client cannot set it: new objects are then
	// kept for this long after somebody takes the hold off.
	EventHold *EventHold `xml:"DefaultEventHold"`
}

// EventHold is for how long an object is kept after its event: Days or Years.
type EventHold struct {
	Days  int `xml:"Days,omitempty"`
	Years int `xml:"Years,omitempty"`
}

type objectLockConfiguration struct {
	XMLName   xml.Name          `xml:"ObjectLockConfiguration"`
	Namespace string            `xml:"xmlns,attr,omitempty"`
	Enabled   string            `xml:"ObjectLockEnabled"`
	Default   *DefaultRetention `xml:"Rule>DefaultRetention"`
}

// SetDefaultRetention keeps the objects that are written to a bucket from now on.
// Objects that are there stay as they are. A bucket without ObjectLock is an error
// satisfying IsNotFound: S3 would turn it on, which cannot be undone.
func (c *S3) SetDefaultRetention(ctx context.Context, bucket string, retention DefaultRetention) error {
	if err := retention.Mode.validate(); err != nil {
		return err
	}
	if retention.EventHold != nil {
		return fmt.Errorf("aws s3: a default event hold cannot be set, got %+v", *retention.EventHold)
	}
	if retention.Days < 0 || retention.Years < 0 || (retention.Days > 0) == (retention.Years > 0) {
		return fmt.Errorf("aws s3: a default retention needs either days or years, got %+v", retention)
	}
	if _, err := c.objectLock(ctx, bucket); err != nil {
		return fmt.Errorf("aws s3: setting the default retention of %s: %w", bucket, err)
	}
	return c.putSetting(ctx, "PutObjectLockConfiguration", subresource{S3ObjectRef{Bucket: bucket}, "object-lock"},
		objectLockConfiguration{Namespace: s3Namespace, Enabled: "Enabled", Default: &retention})
}

// GetDefaultRetention reads how long a bucket keeps new objects. It is nil for a
// bucket with ObjectLock that has no default, and an error satisfying IsNotFound
// for one without ObjectLock.
func (c *S3) GetDefaultRetention(ctx context.Context, bucket string) (*DefaultRetention, error) {
	out, err := c.objectLock(ctx, bucket)
	if err != nil {
		return nil, err
	}
	return out.Default, nil
}

func (c *S3) objectLock(ctx context.Context, bucket string) (*objectLockConfiguration, error) {
	const operation = "GetObjectLockConfiguration"
	var out objectLockConfiguration
	if err := c.getSetting(ctx, operation, subresource{S3ObjectRef{Bucket: bucket}, "object-lock"}, &out); err != nil {
		return nil, err
	}
	if out.Enabled != "Enabled" {
		return nil, &APIError{Service: "s3", Operation: operation, StatusCode: http.StatusOK, Code: "ObjectLockConfigurationNotFoundError", Message: "Object Lock is not enabled"}
	}
	return &out, nil
}

// Retention keeps one version of an object until a time.
type Retention struct {
	Mode  LockMode
	Until time.Time
	// EventHold is set by others, and this client cannot set it. While it is on, Until
	// can still move: the object is kept for this long after somebody takes it off.
	EventHold *EventHold
}

type retentionXML struct {
	XMLName   xml.Name `xml:"Retention"`
	Namespace string   `xml:"xmlns,attr,omitempty"`
	Mode      LockMode `xml:"Mode"`
	Until     string   `xml:"RetainUntilDate"`
	EventHold string   `xml:"EventHold,omitempty"`
	// HoldFor is how long the object is kept after its event.
	HoldFor *EventHold `xml:"EventHoldDuration"`
}

func (r Retention) validate() error {
	if r.Until.IsZero() {
		return fmt.Errorf("aws s3: a retention needs a time to end")
	}
	if r.EventHold != nil {
		return fmt.Errorf("aws s3: an event hold cannot be set")
	}
	return r.Mode.validate()
}

// until is in whole seconds, and never earlier than Until.
func (r Retention) until() string {
	return r.Until.Add(time.Second - 1).UTC().Truncate(time.Second).Format(time.RFC3339)
}

// SetRetention keeps the newest version of an object. S3 refuses to shorten what
// is there.
func (c *S3) SetRetention(ctx context.Context, ref S3ObjectRef, retention Retention) error {
	if err := retention.validate(); err != nil {
		return err
	}
	return c.putSetting(ctx, "PutObjectRetention", subresource{ref, "retention"}, retentionXML{Namespace: s3Namespace, Mode: retention.Mode, Until: retention.until()})
}

// GetRetention reads how long the newest version of an object is kept. One that is
// not is an error satisfying IsNotFound.
func (c *S3) GetRetention(ctx context.Context, ref S3ObjectRef) (*Retention, error) {
	var out retentionXML
	if err := c.getSetting(ctx, "GetObjectRetention", subresource{ref, "retention"}, &out); err != nil {
		return nil, err
	}
	until, err := time.Parse(time.RFC3339, out.Until)
	if err != nil {
		return nil, fmt.Errorf("aws s3 GetObjectRetention: %w", err)
	}
	kept := &Retention{Mode: out.Mode, Until: until}
	if out.EventHold == "ON" {
		kept.EventHold = &EventHold{}
		if out.HoldFor != nil {
			kept.EventHold = out.HoldFor
		}
	}
	return kept, nil
}

type legalHold struct {
	XMLName   xml.Name `xml:"LegalHold"`
	Namespace string   `xml:"xmlns,attr,omitempty"`
	Status    string   `xml:"Status"`
}

func onOff(on bool) string {
	if on {
		return "ON"
	}
	return "OFF"
}

// SetLegalHold keeps the newest version of an object until the hold is taken off,
// whatever its Retention.
func (c *S3) SetLegalHold(ctx context.Context, ref S3ObjectRef, on bool) error {
	return c.putSetting(ctx, "PutObjectLegalHold", subresource{ref, "legal-hold"}, legalHold{Namespace: s3Namespace, Status: onOff(on)})
}

type publicAccessBlock struct {
	XMLName               xml.Name `xml:"PublicAccessBlockConfiguration"`
	Namespace             string   `xml:"xmlns,attr"`
	BlockPublicAcls       bool     `xml:"BlockPublicAcls"`
	IgnorePublicAcls      bool     `xml:"IgnorePublicAcls"`
	BlockPublicPolicy     bool     `xml:"BlockPublicPolicy"`
	RestrictPublicBuckets bool     `xml:"RestrictPublicBuckets"`
}

// BlockPublicAccess keeps the public out of a bucket, whatever its policy and ACLs
// say. Another account that the policy names is not the public, but gets nothing
// while the policy also lets the public in.
func (c *S3) BlockPublicAccess(ctx context.Context, bucket string) error {
	return c.putSetting(ctx, "PutPublicAccessBlock", subresource{S3ObjectRef{Bucket: bucket}, "publicAccessBlock"},
		publicAccessBlock{Namespace: s3Namespace, BlockPublicAcls: true, IgnorePublicAcls: true, BlockPublicPolicy: true, RestrictPublicBuckets: true})
}

type encryptionConfiguration struct {
	XMLName   xml.Name `xml:"ServerSideEncryptionConfiguration"`
	Namespace string   `xml:"xmlns,attr"`
	Algorithm string   `xml:"Rule>ApplyServerSideEncryptionByDefault>SSEAlgorithm"`
	KeyID     string   `xml:"Rule>ApplyServerSideEncryptionByDefault>KMSMasterKeyID"`
	BucketKey bool     `xml:"Rule>BucketKeyEnabled"`
}

// EncryptWithKey encrypts new objects of a bucket with a KMS key, given by its ARN,
// unless an upload asks for something else: only a bucket policy can prevent that.
// Whoever reads them then needs kms:Decrypt on it, and deleting the key loses them.
func (c *S3) EncryptWithKey(ctx context.Context, bucket, keyARN string) error {
	return c.putSetting(ctx, "PutBucketEncryption", subresource{S3ObjectRef{Bucket: bucket}, "encryption"},
		encryptionConfiguration{Namespace: s3Namespace, Algorithm: "aws:kms", KeyID: keyARN, BucketKey: true})
}

// lockHeaders are those of an upload whose object is kept.
func (o PutObjectOptions) lockHeaders() (map[string]string, error) {
	headers := map[string]string{}
	if o.Retention != nil {
		if err := o.Retention.validate(); err != nil {
			return nil, err
		}
		headers["x-amz-object-lock-mode"], headers["x-amz-object-lock-retain-until-date"] = string(o.Retention.Mode), o.Retention.until()
	}
	if o.LegalHold {
		headers["x-amz-object-lock-legal-hold"] = onOff(true)
	}
	return headers, nil
}
