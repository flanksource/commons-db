// Package s3test serves an in-memory S3 over HTTP for specs that need what the
// usual emulators lack: If-Match and If-None-Match that are atomic under a race,
// listings paged over the live keys as S3 pages them, and injected faults.
package s3test

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/commons/http/middlewares/awssigv4"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
)

// Bucket is the one bucket the server holds.
const Bucket = "s3test"

const defaultPage = 1000

// Operation names a request for Options.Fault and Server.Count.
type Operation string

const (
	Put    Operation = "PUT"
	Get    Operation = "GET"
	Head   Operation = "HEAD"
	Delete Operation = "DELETE"
	List   Operation = "LIST"
)

// Request is one request as a fault or an observer sees it. Key is the prefix
// of a listing, whose After is the key its page starts behind.
type Request struct {
	Operation Operation
	Key       string
	After     string
}

// Fault is what goes wrong with a request.
type Fault int

const (
	// None serves the request.
	None Fault = iota
	// Refuse answers 500 and does nothing.
	Refuse
	// LoseReply does what was asked, then drops the connection.
	LoseReply
)

type Options struct {
	// Page is how many keys a listing page holds; 0 is S3's 1000.
	Page int
	// Fault is asked about every request before it is served. It may block, or
	// change the bucket, to order what happens around it.
	Fault func(Request) Fault
}

// Server is a running S3 with one bucket. It is safe for concurrent use.
type Server struct {
	http    *httptest.Server
	options Options

	mu      sync.Mutex
	objects map[string]object
	version int
	counts  map[Operation]int
}

type object struct {
	data     []byte
	etag     string
	modified time.Time
}

// New starts a server; the caller closes it.
func New(options Options) *Server {
	if options.Page == 0 {
		options.Page = defaultPage
	}
	s := &Server{options: options, objects: map[string]object{}, counts: map[Operation]int{}}
	s.http = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

func (s *Server) Close() { s.http.Close() }

// Session is a session of the server; address buckets with S3Options.PathStyle.
func (s *Server) Session() (*cloudaws.Session, error) {
	return cloudaws.NewSession(cloudaws.SessionOptions{
		Region: "us-east-1", Endpoint: s.http.URL,
		Credentials: awssigv4.NewStaticCredentialsProvider(awssigv4.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}),
	})
}

// Count is how many requests of operation were received.
func (s *Server) Count(operation Operation) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[operation]
}

// Keys are the keys held, sorted.
func (s *Server) Keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keys("", "")
}

// keys are the sorted keys under prefix behind after; mu must be held.
func (s *Server) keys(prefix, after string) []string {
	var keys []string
	for key := range s.objects {
		if strings.HasPrefix(key, prefix) && key > after {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	key, ok := strings.CutPrefix(r.URL.Path, "/"+Bucket)
	if !ok {
		fail(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	request := Request{Operation: Operation(r.Method), Key: strings.TrimPrefix(key, "/")}
	if request.Key == "" && r.Method == http.MethodGet {
		request = Request{Operation: List, Key: r.URL.Query().Get("prefix"), After: r.URL.Query().Get("continuation-token")}
	}
	s.mu.Lock()
	s.counts[request.Operation]++
	s.mu.Unlock()
	fault := None
	if s.options.Fault != nil {
		fault = s.options.Fault(request)
	}
	switch fault {
	case Refuse:
		fail(w, http.StatusInternalServerError, "InternalError")
		return
	case LoseReply:
		s.handle(httptest.NewRecorder(), r, request)
		panic(http.ErrAbortHandler)
	}
	s.handle(w, r, request)
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request, request Request) {
	switch request.Operation {
	case Put:
		s.put(w, r, request.Key)
	case Get, Head:
		s.get(w, request)
	case Delete:
		s.mu.Lock()
		delete(s.objects, request.Key)
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case List:
		s.list(w, r, request)
	default:
		fail(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}

func (s *Server) put(w http.ResponseWriter, r *http.Request, key string) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		fail(w, http.StatusBadRequest, "IncompleteBody")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	held, exists := s.objects[key]
	if r.Header.Get("If-None-Match") == "*" && exists {
		fail(w, http.StatusPreconditionFailed, "PreconditionFailed")
		return
	}
	if match := r.Header.Get("If-Match"); match != "" {
		if !exists {
			fail(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		if match != held.etag {
			fail(w, http.StatusPreconditionFailed, "PreconditionFailed")
			return
		}
	}
	s.version++
	sum := md5.Sum(data)
	// As S3's: a digest of the content, so writing the same bytes again keeps it.
	stored := object{data: data, etag: `"` + hex.EncodeToString(sum[:]) + `"`, modified: time.Now()}
	s.objects[key] = stored
	w.Header().Set("ETag", stored.etag)
}

func (s *Server) get(w http.ResponseWriter, request Request) {
	s.mu.Lock()
	held, ok := s.objects[request.Key]
	s.mu.Unlock()
	if !ok {
		fail(w, http.StatusNotFound, "NoSuchKey")
		return
	}
	w.Header().Set("ETag", held.etag)
	w.Header().Set("Last-Modified", held.modified.UTC().Format(http.TimeFormat))
	w.Header().Set("Content-Length", strconv.Itoa(len(held.data)))
	if request.Operation == Get {
		_, _ = w.Write(held.data)
	}
}

type listing struct {
	XMLName  xml.Name            `xml:"ListBucketResult"`
	Contents []cloudaws.S3Object `xml:"Contents"`
	KeyCount int                 `xml:"KeyCount"`
	Next     string              `xml:"NextContinuationToken,omitempty"`
}

// list answers one page of the keys held now: a key created behind the page
// another request already read is missed, as it is on S3.
func (s *Server) list(w http.ResponseWriter, r *http.Request, request Request) {
	page := s.options.Page
	if asked, err := strconv.Atoi(r.URL.Query().Get("max-keys")); err == nil {
		page = min(page, asked)
	}
	s.mu.Lock()
	keys := s.keys(request.Key, request.After)
	var out listing
	if len(keys) > page {
		keys = keys[:page]
		out.Next = keys[page-1]
	}
	for _, key := range keys {
		held := s.objects[key]
		out.Contents = append(out.Contents, cloudaws.S3Object{Key: key, Size: int64(len(held.data)), ETag: held.etag, LastModified: held.modified.UTC()})
	}
	s.mu.Unlock()
	out.KeyCount = len(out.Contents)
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(out)
}

func fail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, code)
}
