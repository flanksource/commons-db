package gcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	chttp "github.com/flanksource/commons/http"

	"github.com/flanksource/commons-db/cloud/internal/endpoint"
)

const (
	storageDefaultRoot = "https://storage.googleapis.com"
	storageAPIPath     = "/storage/v1"
	storageUploadPath  = "/upload/storage/v1"

	// StorageEmulatorHostEnv is honoured when no endpoint is configured, matching
	// the convention used by the Google Cloud Storage client libraries.
	StorageEmulatorHostEnv = "STORAGE_EMULATOR_HOST"

	// DefaultUploadChunkSize is how much of a streamed upload is held in memory
	// at once.
	DefaultUploadChunkSize = 8 << 20
	// uploadChunkAlignment is the multiple of bytes GCS requires for every
	// resumable chunk except the last.
	uploadChunkAlignment = 256 << 10
)

// StorageClient talks to the Cloud Storage JSON API.
type StorageClient struct {
	*api
	// once sends nothing again that may have worked: a second conditional upload would
	// find the object of the first.
	once *api
	// session sends no token: the address of a resumable session is one.
	session *api
	// uploadBase is the root of the upload endpoints.
	uploadBase string
}

// Object is the subset of Cloud Storage object metadata commons-db reads.
type Object struct {
	Bucket      string
	Name        string
	ContentType string
	Size        int64
	Updated     time.Time
	// Generation changes with every write of the object.
	Generation int64
}

type objectWire struct {
	Bucket      string      `json:"bucket"`
	Name        string      `json:"name"`
	ContentType string      `json:"contentType"`
	Size        json.Number `json:"size"`
	Updated     time.Time   `json:"updated"`
	Generation  json.Number `json:"generation"`
}

// UnmarshalJSON decodes the API form, where size and generation are
// string-encoded int64s.
func (o *Object) UnmarshalJSON(data []byte) error {
	var wire objectWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	var size, generation int64
	var err error
	if wire.Size != "" {
		if size, err = wire.Size.Int64(); err != nil {
			return fmt.Errorf("invalid object size %q: %w", wire.Size, err)
		}
	}
	if wire.Generation != "" {
		if generation, err = wire.Generation.Int64(); err != nil {
			return fmt.Errorf("invalid object generation %q: %w", wire.Generation, err)
		}
	}
	*o = Object{Bucket: wire.Bucket, Name: wire.Name, ContentType: wire.ContentType, Size: size, Updated: wire.Updated, Generation: generation}
	return nil
}

// NewStorageClient builds a Cloud Storage client. With no Endpoint it uses
// STORAGE_EMULATOR_HOST when set, else storage.googleapis.com. An endpoint may
// be the server root or carry the /storage/v1 path.
func NewStorageClient(opts Options) (*StorageClient, error) {
	root, err := storageRoot(opts.Endpoint)
	if err != nil {
		return nil, err
	}
	opts.Endpoint = root
	client, err := newAPI(opts, root, storageAPIPath)
	if err != nil {
		return nil, err
	}
	once, err := newAPI(opts, root, storageAPIPath)
	if err != nil {
		return nil, err
	}
	limited := chttp.RetryOnStatus(retryAttempts, retryDelay, http.StatusTooManyRequests)
	once.http.RetryStrategy(func(resp *chttp.Response, err error, attempt int) (bool, time.Duration) {
		if err != nil {
			return false, 0
		}
		return limited(resp, err, attempt)
	})
	// Streams outlive the default whole-request timeout; contexts bound them.
	client.http.Timeout(0)
	once.http.Timeout(0)
	session, err := newAPI(Options{SkipTLSVerify: opts.SkipTLSVerify}, root, storageAPIPath)
	if err != nil {
		return nil, err
	}
	session.http.Timeout(0)
	return &StorageClient{api: client, once: once, session: session, uploadBase: root + storageUploadPath}, nil
}

func storageRoot(endpoint string) (string, error) {
	if endpoint == "" {
		endpoint = os.Getenv(StorageEmulatorHostEnv)
	}
	if endpoint == "" {
		return storageDefaultRoot, nil
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "http://" + endpoint
	}
	root, err := cleanRoot(endpoint)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(root, storageAPIPath), nil
}

func (s *StorageClient) bucketURL(bucket string) string {
	return s.base + "/b/" + url.PathEscape(bucket)
}

func (s *StorageClient) objectURL(bucket, name string) string {
	return s.bucketURL(bucket) + "/o/" + url.PathEscape(name)
}

// ObjectPage is one page of an object listing.
type ObjectPage struct {
	Objects       []*Object
	NextPageToken string
}

// ListObjectsPage lists one page of objects whose names start with prefix.
func (s *StorageClient) ListObjectsPage(ctx context.Context, bucket, prefix, pageToken string) (*ObjectPage, error) {
	query := url.Values{}
	if prefix != "" {
		query.Set("prefix", prefix)
	}
	if pageToken != "" {
		query.Set("pageToken", pageToken)
	}
	var out struct {
		Items         []*Object `json:"items"`
		NextPageToken string    `json:"nextPageToken"`
	}
	err := s.do(ctx, call{Method: http.MethodGet, URL: withQuery(s.bucketURL(bucket)+"/o", query), Out: &out})
	if err != nil {
		return nil, err
	}
	return &ObjectPage{Objects: out.Items, NextPageToken: out.NextPageToken}, nil
}

// ListObjects lists every object whose name starts with prefix, following pages.
func (s *StorageClient) ListObjects(ctx context.Context, bucket, prefix string) ([]*Object, error) {
	var objects []*Object
	token := ""
	for {
		page, err := s.ListObjectsPage(ctx, bucket, prefix, token)
		if err != nil {
			return nil, err
		}
		objects = append(objects, page.Objects...)
		if page.NextPageToken == "" {
			return objects, nil
		}
		token = page.NextPageToken
	}
}

// GetObject reads an object's metadata.
func (s *StorageClient) GetObject(ctx context.Context, bucket, name string) (*Object, error) {
	var object Object
	if err := s.do(ctx, call{Method: http.MethodGet, URL: s.objectURL(bucket, name), Out: &object}); err != nil {
		return nil, err
	}
	return &object, nil
}

// OpenObject streams an object's content; the caller closes the reader.
func (s *StorageClient) OpenObject(ctx context.Context, bucket, name string) (io.ReadCloser, error) {
	resp, err := s.send(ctx, call{Method: http.MethodGet, URL: withQuery(s.objectURL(bucket, name), url.Values{"alt": {"media"}})})
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// DeleteObject removes an object; a missing object is an error satisfying IsNotFound.
func (s *StorageClient) DeleteObject(ctx context.Context, bucket, name string) error {
	return s.do(ctx, call{Method: http.MethodDelete, URL: s.objectURL(bucket, name)})
}

// WriteObjectOptions describes an upload.
type WriteObjectOptions struct {
	Bucket      string
	Name        string
	Body        io.Reader
	ContentType string
	// ChunkSize bounds memory use and must be a multiple of 256 KiB;
	// DefaultUploadChunkSize when zero.
	ChunkSize int
	// IfAbsent writes the object only if the name does not exist
	// (ifGenerationMatch=0). An existing object fails with an error satisfying
	// IsPreconditionFailed, and of several racing writers exactly one succeeds. Any
	// other error can mean that the object was written.
	IfAbsent bool
	// IfGeneration, when not zero, writes the object only while it is at that
	// generation (ifGenerationMatch). Failures are as with IfAbsent.
	IfGeneration int64
}

// WriteObject uploads Body. A body shorter than one chunk is sent in a single
// request; anything else, or of unknown length, is streamed through a
// resumable session one chunk at a time, so memory use stays at one chunk.
func (s *StorageClient) WriteObject(ctx context.Context, o WriteObjectOptions) (*Object, error) {
	if o.IfAbsent && o.IfGeneration != 0 {
		return nil, fmt.Errorf("gcp: %s/%s cannot both be absent and at generation %d", o.Bucket, o.Name, o.IfGeneration)
	}
	chunkSize := o.ChunkSize
	if chunkSize == 0 {
		chunkSize = DefaultUploadChunkSize
	}
	if chunkSize%uploadChunkAlignment != 0 {
		return nil, fmt.Errorf("gcp: upload chunk size %d is not a multiple of %d", chunkSize, uploadChunkAlignment)
	}
	buf := make([]byte, chunkSize)
	n, err := io.ReadFull(o.Body, buf)
	switch {
	case err == nil:
		return s.uploadResumable(ctx, o, buf)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return s.uploadMedia(ctx, o, buf[:n])
	default:
		return nil, fmt.Errorf("gcp: reading upload body for %s: %w", o.Name, err)
	}
}

func (o WriteObjectOptions) contentType() string {
	if o.ContentType == "" {
		return "application/octet-stream"
	}
	return o.ContentType
}

func (s *StorageClient) uploadURL(o WriteObjectOptions, uploadType string) string {
	query := url.Values{"uploadType": {uploadType}, "name": {o.Name}}
	if o.IfAbsent || o.IfGeneration != 0 {
		query.Set("ifGenerationMatch", strconv.FormatInt(o.IfGeneration, 10))
	}
	return withQuery(s.uploadBase+"/b/"+url.PathEscape(o.Bucket)+"/o", query)
}

func (s *StorageClient) uploadMedia(ctx context.Context, o WriteObjectOptions, data []byte) (*Object, error) {
	client := s.api
	if o.IfAbsent || o.IfGeneration != 0 {
		client = s.once
	}
	var object Object
	err := client.do(ctx, call{
		Method:  http.MethodPost,
		URL:     s.uploadURL(o, "media"),
		Headers: map[string]string{"Content-Type": o.contentType()},
		Body:    data,
		Out:     &object,
	})
	if err != nil {
		return nil, fmt.Errorf("gcp: uploading %s/%s: %w", o.Bucket, o.Name, err)
	}
	return &object, nil
}

func (s *StorageClient) startResumable(ctx context.Context, o WriteObjectOptions) (string, error) {
	resp, err := s.send(ctx, call{
		Method:  http.MethodPost,
		URL:     s.uploadURL(o, "resumable"),
		Headers: map[string]string{"X-Upload-Content-Type": o.contentType()},
		Body:    map[string]string{"name": o.Name, "contentType": o.contentType()},
	})
	if err != nil {
		return "", fmt.Errorf("gcp: starting upload of %s/%s: %w", o.Bucket, o.Name, err)
	}
	defer resp.Body.Close()
	session := resp.Header.Get("Location")
	if session == "" {
		return "", fmt.Errorf("gcp: starting upload of %s/%s: response has no session Location", o.Bucket, o.Name)
	}
	if strings.HasPrefix(s.uploadBase, "https:") && !endpoint.Secure(session) {
		return "", fmt.Errorf("gcp: starting upload of %s/%s: the session is at %s, and not at an https URL", o.Bucket, o.Name, endpoint.Redact(session))
	}
	return session, nil
}

func (s *StorageClient) uploadResumable(ctx context.Context, o WriteObjectOptions, first []byte) (*Object, error) {
	session, err := s.startResumable(ctx, o)
	if err != nil {
		return nil, err
	}
	rest := bufio.NewReader(o.Body)
	chunk, offset := first, int64(0)
	for {
		_, peekErr := rest.Peek(1)
		last := errors.Is(peekErr, io.EOF)
		if peekErr != nil && !last {
			return nil, fmt.Errorf("gcp: reading upload body for %s: %w", o.Name, peekErr)
		}
		object, err := s.putChunk(ctx, session, chunk, offset, last)
		if err != nil || last {
			return object, err
		}
		offset += int64(len(chunk))
		n, readErr := io.ReadFull(rest, first)
		if readErr != nil && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return nil, fmt.Errorf("gcp: reading upload body for %s: %w", o.Name, readErr)
		}
		chunk = first[:n]
	}
}

// putChunk sends one chunk of a resumable session, and again what the server did
// not store of it. The last returns the created object.
func (s *StorageClient) putChunk(ctx context.Context, session string, chunk []byte, offset int64, last bool) (*Object, error) {
	end := offset + int64(len(chunk))
	for stalled := 0; ; {
		object, stored, err := s.putRange(ctx, session, chunk, offset, last)
		switch {
		case err != nil || object != nil:
			return object, err
		case stored < offset || stored > end:
			return nil, fmt.Errorf("gcp: uploading bytes %d to %d: the server has %d bytes", offset, end, stored)
		case stored == end && !last:
			return nil, nil
		case stored > offset:
			stalled = 0
		default:
			if stalled++; stalled == retryAttempts {
				return nil, fmt.Errorf("gcp: uploading bytes %d to %d: the server takes no more than %d", offset, end, stored)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(retryDelay << stalled):
			}
		}
		chunk, offset = chunk[stored-offset:], stored
	}
}

// putRange sends bytes of a resumable session once. It returns the object when that
// completes it, or else how many bytes the server has from the start.
func (s *StorageClient) putRange(ctx context.Context, session string, data []byte, offset int64, last bool) (*Object, int64, error) {
	total, sent := "*", "*"
	if last {
		total = fmt.Sprint(offset + int64(len(data)))
	}
	if len(data) > 0 {
		sent = fmt.Sprintf("%d-%d", offset, offset+int64(len(data))-1)
	}
	contentRange := "bytes " + sent + "/" + total
	resp, err := s.session.send(ctx, call{
		Method:       http.MethodPut,
		URL:          session,
		Headers:      map[string]string{"Content-Range": contentRange},
		Body:         data,
		AcceptStatus: []int{http.StatusPermanentRedirect},
	})
	if err != nil {
		return nil, 0, fmt.Errorf("gcp: uploading %s: %w", contentRange, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusPermanentRedirect {
		stored, err := storedBytes(resp.Header.Get("Range"))
		return nil, stored, err
	}
	if !last {
		return nil, 0, fmt.Errorf("gcp: uploading %s: the server ended the upload early", contentRange)
	}
	var object Object
	if err := json.NewDecoder(resp.Body).Decode(&object); err != nil {
		return nil, 0, fmt.Errorf("gcp: decoding upload result: %w", err)
	}
	return &object, 0, nil
}

// storedBytes reads the Range of an unfinished upload, such as bytes=0-524287. There
// is none while the server has nothing.
func storedBytes(header string) (int64, error) {
	if header == "" {
		return 0, nil
	}
	last, err := strconv.ParseInt(strings.TrimPrefix(header, "bytes=0-"), 10, 64)
	if err != nil || last < 0 {
		return 0, fmt.Errorf("gcp: an upload has the invalid Range %q", header)
	}
	return last + 1, nil
}
