// Package objectstore keeps leases in an object store that can swap an object
// only if it is unchanged, such as S3, R2 or GCS, so hosts that share nothing
// but a bucket can elect one of themselves and find out how to reach it.
//
// The lease of a key is one object, <prefix>/_owner/<scope>/<key>.json, written
// by its holder at every renewal and never deleted. Another host takes it over
// once it is released, or once it has not changed for its TTL as measured on
// that host's own clock: no two hosts' clocks are ever compared.
//
// A lease elects; it does not fence. A holder that was paused can still write
// after another took over, so what it guards must refuse a stale writer itself.
package objectstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/flanksource/commons-db/lease"
)

// ErrConflict is returned by Objects when the object is not as the caller read it.
var ErrConflict = errors.New("object changed since it was read")

// Objects is where lease records are kept. Of several writers racing to create
// or swap one object exactly one succeeds. An error other than ErrConflict can
// mean that the object was written.
type Objects interface {
	// Get reads key and the version Swap takes, or fails with fs.ErrNotExist.
	Get(ctx context.Context, key string) (data []byte, version string, err error)
	// Create writes key, or fails with ErrConflict when it exists.
	Create(ctx context.Context, key string, data []byte) error
	// Swap overwrites key, or fails with ErrConflict when it is not at version.
	Swap(ctx context.Context, key string, data []byte, version string) error
}

// Announcement is how other hosts reach the holder of a lease. Everyone who can
// read the bucket can read it.
type Announcement struct {
	// Endpoints are URLs the holder serves, the ones to try first first.
	Endpoints []string `json:"endpoints,omitempty"`
	// CertSHA256 is the hex digest of the certificate those endpoints present.
	CertSHA256 string `json:"certSHA256,omitempty"`
	// Secret is what a caller proves that it can read the bucket with.
	Secret string `json:"secret,omitempty"`
}

// Options configure a Locker.
type Options struct {
	lease.ExpiringOptions
	// Prefix is what the lease objects are kept under.
	Prefix string
	// Announce is asked for what to publish with the lease of key whenever it is
	// acquired or renewed. Nil publishes nothing.
	Announce func(key string) Announcement
}

// Locker is a lease.Locker over an object store. It has only mutexes: read and
// group locks are refused.
type Locker struct {
	*lease.Backend
	store *store
}

// Pointer says who holds a lease and how to reach it.
type Pointer struct {
	// Epoch counts the acquisitions of the lease, and never goes back.
	Epoch  int64
	Holder string
	Since  time.Time
	Announcement
}

// New keeps leases in objects. Waiting for a lease reads its object every
// RetryInterval, by default every two seconds or a third of a shorter TTL.
func New(objects Objects, options Options) (*Locker, error) {
	if objects == nil {
		return nil, errors.New("an object store is required for leases")
	}
	polls := options.RetryInterval == 0
	expiring, err := lease.NormalizeExpiring(options.ExpiringOptions)
	if err != nil {
		return nil, err
	}
	if polls {
		expiring.RetryInterval = min(2*time.Second, expiring.TTL/3)
	}
	options.ExpiringOptions = expiring
	s := &store{objects: objects, options: options, observations: map[string]observation{}}
	return &Locker{Backend: &lease.Backend{Options: expiring.Options, TTL: expiring.TTL, Begin: s.begin, Holders: s.holders}, store: s}, nil
}

// Pointer is the holder of key's lease, reporting false when nobody holds it. A
// holder that died is reported until this locker has seen its lease unchanged
// for the TTL.
func (l *Locker) Pointer(ctx context.Context, key string) (Pointer, bool, error) {
	current, _, err := l.store.read(ctx, l.store.path(l.Options.Scope, key))
	if err != nil || l.store.free(current) {
		return Pointer{}, false, err
	}
	return Pointer{Epoch: current.Epoch, Holder: current.Holder, Since: current.Since, Announcement: current.Announcement}, true, nil
}

// record is a lease object. Revision grows with every write, so an unchanged one
// says that the holder did not renew.
type record struct {
	Epoch    int64     `json:"epoch"`
	Revision int64     `json:"revision"`
	Token    string    `json:"token"`
	Holder   string    `json:"holder"`
	Since    time.Time `json:"since"`
	TTL      int64     `json:"ttlSeconds"`
	Released bool      `json:"released,omitempty"`
	Announcement

	path string
}

// observation is when this process first saw a revision.
type observation struct {
	revision int64
	token    string
	since    time.Time
}

type store struct {
	objects Objects
	options Options

	mu           sync.Mutex
	observations map[string]observation
}

func (s *store) path(scope, key string) string {
	prefix := strings.TrimSuffix(s.options.Prefix, "/")
	if prefix != "" {
		prefix += "/"
	}
	return fmt.Sprintf("%s_owner/%s/%s.json", prefix, scope, key)
}

// read is the record at path and its version; a missing one is the zero record
// at version "".
func (s *store) read(ctx context.Context, path string) (record, string, error) {
	data, version, err := s.objects.Get(ctx, path)
	if errors.Is(err, fs.ErrNotExist) {
		return record{}, "", nil
	}
	if err != nil {
		return record{}, "", fmt.Errorf("read lease %s: %w", path, err)
	}
	var current record
	if err := json.Unmarshal(data, &current); err != nil {
		return record{}, "", fmt.Errorf("lease %s: %w", path, err)
	}
	if current.Token == "" || current.Revision <= 0 || current.Epoch <= 0 || current.TTL < 3 || current.TTL > 86400 {
		return record{}, "", fmt.Errorf("lease %s is not a lease record", path)
	}
	current.path = path
	s.mu.Lock()
	defer s.mu.Unlock()
	if seen := s.observations[path]; seen.revision != current.Revision || seen.token != current.Token {
		s.observations[path] = observation{revision: current.Revision, token: current.Token, since: time.Now()}
	}
	return current, version, nil
}

// free reports whether nobody holds the lease current records.
func (s *store) free(current record) bool {
	if current.Token == "" || current.Released {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Since(s.observations[current.path].since) >= time.Duration(current.TTL)*time.Second
}

func (s *store) holders(ctx context.Context, req lease.Request) ([]lease.Holder, error) {
	current, _, err := s.read(ctx, s.path(req.Scope, req.Key))
	if err != nil || s.free(current) {
		return nil, err
	}
	return []lease.Holder{{Name: current.Holder, Mode: lease.WriteMode.String(), Since: current.Since}}, nil
}

func (s *store) begin(req lease.Request, _ bool) lease.Acquisition {
	if req.Mode != lease.WriteMode {
		return lease.RefusedAcquisition{Err: fmt.Errorf("%s locks are not supported by the object store backend", req.Mode)}
	}
	return &acquisition{store: s, Request: req, path: s.path(req.Scope, req.Key), token: uuid.NewString()}
}

// acquisition is one attempt to hold a lease, and the ownership it becomes.
type acquisition struct {
	*store
	lease.Request
	path, token string
	// uncertain is set when a failed attempt may have written the lease.
	uncertain bool
}

func (a *acquisition) owns(current record) bool { return current.Token == a.token && !current.Released }

func (a *acquisition) Try(ctx context.Context) (lease.Ownership, error) {
	err := a.edit(ctx, func(current record) (record, error) {
		if a.owns(current) {
			return current, nil
		}
		if !a.free(current) {
			return record{}, lease.ErrBusy
		}
		return record{Epoch: current.Epoch + 1, Token: a.token, Holder: a.Holder, Since: time.Now().UTC()}, nil
	})
	if err != nil {
		a.uncertain = err != lease.ErrBusy
		return nil, err
	}
	a.uncertain = false
	return a, nil
}

func (a *acquisition) Abandon(ctx context.Context) error {
	if !a.uncertain {
		return nil
	}
	return a.Unlock(ctx)
}

func (a *acquisition) Renew(ctx context.Context) error {
	return a.edit(ctx, func(current record) (record, error) {
		if !a.owns(current) {
			return record{}, lease.ErrNotOwned
		}
		return current, nil
	})
}

// Unlock marks the lease released. The object stays, so its epoch only grows.
func (a *acquisition) Unlock(ctx context.Context) error {
	err := a.edit(ctx, func(current record) (record, error) {
		if !a.owns(current) {
			return record{}, lease.ErrNotOwned
		}
		current.Released = true
		return current, nil
	})
	if errors.Is(err, lease.ErrNotOwned) {
		return nil
	}
	return err
}

// edit replaces the record with what change makes of it, reading it again for
// as long as others write it in between.
func (a *acquisition) edit(ctx context.Context, change func(record) (record, error)) error {
	for ctx.Err() == nil {
		current, version, err := a.read(ctx, a.path)
		if err != nil {
			return err
		}
		next, err := change(current)
		if err != nil {
			return err
		}
		next.Revision, next.TTL = current.Revision+1, int64(a.options.TTL/time.Second)
		next.Announcement = Announcement{}
		if !next.Released && a.options.Announce != nil {
			next.Announcement = a.options.Announce(a.Key)
		}
		err = a.write(ctx, next, version)
		if err == nil || !errors.Is(err, ErrConflict) {
			return err
		}
		if err := lease.Pause(ctx, 10*time.Millisecond); err != nil {
			return err
		}
	}
	return context.Cause(ctx)
}

// write stores next over version. When the reply is lost the object says whether
// it was written.
func (a *acquisition) write(ctx context.Context, next record, version string) error {
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if version == "" {
		err = a.objects.Create(ctx, a.path, data)
	} else {
		err = a.objects.Swap(ctx, a.path, data, version)
	}
	if err == nil || errors.Is(err, ErrConflict) {
		return err
	}
	stored, _, readErr := a.read(ctx, a.path)
	if readErr == nil && stored.Token == next.Token && stored.Revision == next.Revision && stored.Released == next.Released {
		return nil
	}
	return errors.Join(fmt.Errorf("write lease %s: %w", a.path, err), readErr)
}
