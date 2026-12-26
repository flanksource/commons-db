package aws

import (
	"context"
	"crypto/md5"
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

// CreateBucket creates a bucket in the session region.
func (c *S3) CreateBucket(ctx context.Context, bucket string, options CreateBucketOptions) error {
	base, path := c.target(bucket, "")
	op := call{Operation: "CreateBucket", Method: http.MethodPut, BaseURL: base, Path: path, Header: map[string]string{}}
	if region := c.session.Region(); region != "us-east-1" {
		op.Body = `<CreateBucketConfiguration xmlns="` + s3Namespace + `"><LocationConstraint>` + region + `</LocationConstraint></CreateBucketConfiguration>`
	}
	if options.ObjectLock {
		op.Header["x-amz-bucket-object-lock-enabled"] = "true"
	}
	return c.svc.do(ctx, op, nil, nil)
}

// contentMD5 is what S3 wants with everything that can be locked, or that changes
// a bucket. It guards against damage in transit, not against anybody.
func contentMD5(body []byte) string {
	sum := md5.Sum(body)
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
	op.Header = map[string]string{"Content-Type": "application/xml", "Content-MD5": contentMD5(body)}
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
}

type objectLockConfiguration struct {
	XMLName   xml.Name          `xml:"ObjectLockConfiguration"`
	Namespace string            `xml:"xmlns,attr,omitempty"`
	Enabled   string            `xml:"ObjectLockEnabled"`
	Default   *DefaultRetention `xml:"Rule>DefaultRetention"`
}

// SetDefaultRetention keeps the objects that are written to a bucket from now on.
// The bucket must have ObjectLock. Objects that are there stay as they are.
func (c *S3) SetDefaultRetention(ctx context.Context, bucket string, retention DefaultRetention) error {
	if err := retention.Mode.validate(); err != nil {
		return err
	}
	if retention.Days < 0 || retention.Years < 0 || (retention.Days > 0) == (retention.Years > 0) {
		return fmt.Errorf("aws s3: a default retention needs either days or years, got %+v", retention)
	}
	return c.putSetting(ctx, "PutObjectLockConfiguration", subresource{S3ObjectRef{Bucket: bucket}, "object-lock"},
		objectLockConfiguration{Namespace: s3Namespace, Enabled: "Enabled", Default: &retention})
}

// GetDefaultRetention reads how long a bucket keeps new objects. It is nil for a
// bucket with ObjectLock that has no default, and an error satisfying IsNotFound
// for one without ObjectLock.
func (c *S3) GetDefaultRetention(ctx context.Context, bucket string) (*DefaultRetention, error) {
	var out objectLockConfiguration
	if err := c.getSetting(ctx, "GetObjectLockConfiguration", subresource{S3ObjectRef{Bucket: bucket}, "object-lock"}, &out); err != nil {
		return nil, err
	}
	return out.Default, nil
}

// Retention keeps one version of an object until a time.
type Retention struct {
	Mode  LockMode
	Until time.Time
}

type retentionXML struct {
	XMLName   xml.Name `xml:"Retention"`
	Namespace string   `xml:"xmlns,attr,omitempty"`
	Mode      LockMode `xml:"Mode"`
	Until     string   `xml:"RetainUntilDate"`
}

func (r Retention) validate() error {
	if r.Until.IsZero() {
		return fmt.Errorf("aws s3: a retention needs a time to end")
	}
	return r.Mode.validate()
}

func (r Retention) until() string { return r.Until.UTC().Format(time.RFC3339) }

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
	return &Retention{Mode: out.Mode, Until: until}, nil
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

// BlockPublicAccess keeps a bucket private, whatever its policy and ACLs say.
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

// EncryptWithKey encrypts new objects of a bucket with a KMS key, given by its ARN.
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
