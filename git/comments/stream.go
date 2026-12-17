// Package comments stores comment transactions on an independent Git branch.
package comments

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/flanksource/commons-db/git"
)

type Options struct {
	Cache      *git.Cache
	Repository *git.Repository
	Branch     string
	Reads      *ReadCache
	Namespace  string
}

type Store struct {
	*stream
	tx *transaction
}
type stream struct {
	Options
	*branchState
}
type snapshot struct {
	sha       string
	files     map[string][]byte
	indexOnce sync.Once
	byScope   map[scopeKey][]string
	indexErr  error
}
type scopeKey struct{ tenant, scope string }

func (v *snapshot) index() {
	v.byScope = make(map[scopeKey][]string)
	for key := range v.files {
		if !strings.Contains(key, "/threads/") {
			continue
		}
		var root Comment
		if err := v.get(key, &root); err != nil {
			v.indexErr = err
			return
		}
		if !valid(root.ID) || root.TenantID == "" || key != threadPath(root.TenantID, root.ID) || root.Target.ScopeURI == "" || root.Target.URI == "" || root.Version < 1 {
			v.indexErr = fmt.Errorf("%w: invalid thread at %s", ErrInvalid, key)
			return
		}
		k := scopeKey{root.TenantID, root.Target.ScopeURI}
		v.byScope[k] = append(v.byScope[k], root.ID)
	}
	for _, ids := range v.byScope {
		slices.Sort(ids)
	}
}

type transaction struct {
	*snapshot
	base    map[string][]byte
	changes map[string]git.FileChange
	events  []pending
}
type pending struct {
	tenant string
	event  Event
}
type cursor struct {
	ID   string `json:"id"`
	Last int64  `json:"lastSequence"`
}
type manifest struct {
	Format  string            `json:"format"`
	Version int               `json:"version"`
	Tenants map[string]cursor `json:"tenants"`
}

const manifestPath = "manifest.json"

func digest(key string) string    { return fmt.Sprintf("%x", sha256.Sum256([]byte(key))) }
func prefix(tenant string) string { return "tenants/" + digest(tenant) + "/" }
func New(o Options) (*Store, error) {
	if o.Cache == nil || o.Cache.Root == "" || o.Repository == nil {
		return nil, fmt.Errorf("%w: cache root and repository required", ErrInvalid)
	}
	if err := git.ValidateBranchName(o.Branch); err != nil {
		return nil, err
	}
	state, err := o.state()
	if err != nil {
		return nil, err
	}
	return &Store{stream: &stream{Options: o, branchState: state}}, nil
}
func (s *Store) view(ctx context.Context) (*snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.tx != nil {
		return s.tx.snapshot, nil
	}
	return s.read(ctx)
}
func (s *stream) latest(ctx context.Context) (*snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resolve(ctx)
}
func (s *stream) resolve(ctx context.Context) (*snapshot, error) {
	cached := s.current.Load()
	refs, err := s.Repository.LsRemote(git.WithFreshRefs(ctx))
	if err != nil {
		return nil, err
	}
	for _, r := range refs.Branches {
		if r.Name != s.Branch {
			continue
		}
		if cached != nil && cached.sha == r.SHA {
			return cached, nil
		}
		var snap *snapshot
		if cached != nil && cached.sha != "" && s.heads != nil {
			snap, err = s.advance(ctx, cached, r.SHA)
		} else {
			snap, err = s.load(ctx, r.SHA)
		}
		if err != nil {
			return nil, err
		}
		s.current.Store(snap)
		return snap, nil
	}
	if cached != nil && cached.sha != "" {
		return nil, fmt.Errorf("comment branch %s disappeared", s.Branch)
	}
	empty := &snapshot{files: map[string][]byte{}}
	s.current.Store(empty)
	return empty, nil
}
func (s *stream) load(ctx context.Context, sha string) (*snapshot, error) {
	paths, err := s.Cache.Files(ctx, s.Repository, sha)
	if err != nil {
		return nil, err
	}
	snap := &snapshot{sha: sha, files: map[string][]byte{}}
	touched := map[string]bool{}
	for _, path := range paths {
		if strings.Contains(path, "/attachments/") {
			snap.files[path] = nil
			continue
		}
		touched[path] = true
	}
	return s.readFiles(ctx, snap, touched)
}
func (s *stream) readFiles(ctx context.Context, snap *snapshot, touched map[string]bool) (*snapshot, error) {
	sha := snap.sha
	var req []git.BlobRequest
	for _, path := range slices.Sorted(maps.Keys(touched)) {
		req = append(req, git.BlobRequest{SHA: sha, Path: path})
	}
	blobs, err := s.Cache.ReadBlobs(ctx, s.Repository, req)
	if err != nil {
		return nil, err
	}
	for i, b := range blobs {
		if !b.Present {
			delete(snap.files, req[i].Path)
			continue
		}
		if !json.Valid(b.Content) {
			return nil, fmt.Errorf("invalid comment record %s at %s", req[i].Path, sha)
		}
		snap.files[req[i].Path] = b.Content
	}
	if _, err = snap.manifest(); err != nil {
		return nil, err
	}
	return snap, nil
}
func (v *snapshot) manifest() (manifest, error) {
	if v.sha == "" {
		return manifest{"git-comments", 1, map[string]cursor{}}, nil
	}
	var m manifest
	if err := v.get(manifestPath, &m); err != nil {
		return m, fmt.Errorf("read manifest at %s: %w", v.sha, err)
	}
	if m.Format != "git-comments" || m.Version != 1 || m.Tenants == nil {
		return m, fmt.Errorf("unsupported comment manifest at %s", v.sha)
	}
	for k, t := range m.Tenants {
		if digest(t.ID) != k || t.Last < 0 {
			return m, fmt.Errorf("invalid tenant cursor %s", k)
		}
	}
	return m, nil
}
func (v *snapshot) get(path string, out any) error {
	b, ok := v.files[path]
	if !ok {
		return ErrNotFound
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}
func (t *transaction) set(path string, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	t.stage(git.FileChange{Path: path, Content: append(b, '\n')})
	return nil
}
func (t *transaction) stage(f git.FileChange) {
	if _, existed := t.base[f.Path]; f.Delete && !existed {
		delete(t.changes, f.Path)
	} else {
		t.changes[f.Path] = f
	}
	if f.Delete {
		delete(t.files, f.Path)
	} else {
		t.files[f.Path] = f.Content
	}
}

func (s *Store) Transaction(ctx context.Context, fn func(*Store) error) error {
	if s.tx != nil {
		return fmt.Errorf("%w: nested transaction", ErrInvalid)
	}
	base, err := s.latest(ctx)
	if err != nil {
		return err
	}
	tx := &transaction{snapshot: &snapshot{sha: base.sha, files: maps.Clone(base.files)}, base: base.files, changes: map[string]git.FileChange{}}
	if err = fn(&Store{stream: s.stream, tx: tx}); err != nil {
		return err
	}
	if len(tx.changes) == 0 {
		return ctx.Err()
	}
	return s.commit(ctx, base, tx)
}

func (s *stream) commit(ctx context.Context, base *snapshot, tx *transaction) error {
	tip := base
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			var err error
			tip, err = s.latest(ctx)
			if err != nil {
				return err
			}
			if base.sha != "" && tip.sha == "" {
				return ErrConflict
			}
			for path := range tx.changes {
				if same, err := s.unchanged(ctx, base, tip, path); err != nil {
					return err
				} else if !same {
					return ErrConflict
				}
			}
		}
		changes, err := tx.prepare(tip)
		if err != nil {
			return err
		}
		sha, err := s.push(ctx, tip.sha, changes, tx.subject())
		if errors.Is(err, git.ErrBaseMoved) || errors.Is(err, git.ErrBranchExists) {
			continue
		}
		if err != nil {
			return err
		}
		next := &snapshot{sha: sha, files: maps.Clone(tip.files)}
		for _, f := range changes {
			if f.Delete {
				delete(next.files, f.Path)
			} else {
				next.files[f.Path] = f.Content
			}
		}
		s.publish(ctx, tip.sha, next)
		return nil
	}
	return ErrConflict
}

func (s *stream) publish(ctx context.Context, parent string, next *snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if previous := s.current.Load(); previous != nil && previous.sha != parent {
		return
	}
	s.current.Store(next)
	if err := s.observe(context.WithoutCancel(ctx), next); err != nil {
		slog.Warn("Git discussion committed but cache observation failed", "sha", next.sha, "error", err)
	}
}

func (s *stream) unchanged(ctx context.Context, base, tip *snapshot, path string) (bool, error) {
	a, exists, err := s.content(ctx, base, path)
	if err != nil {
		return false, err
	}
	b, present, err := s.content(ctx, tip, path)
	if err != nil {
		return false, err
	}
	return exists == present && bytes.Equal(a, b), nil
}

// content returns the bytes at path, reading attachments that load lazily as nil.
func (s *stream) content(ctx context.Context, v *snapshot, path string) ([]byte, bool, error) {
	data, ok := v.files[path]
	if !ok || data != nil {
		return data, ok, nil
	}
	blobs, err := s.Cache.ReadBlobs(ctx, s.Repository, []git.BlobRequest{{SHA: v.sha, Path: path}})
	if err != nil {
		return nil, false, err
	}
	if !blobs[0].Present {
		return nil, false, fmt.Errorf("missing attachment %s at %s", path, v.sha)
	}
	return blobs[0].Content, true, nil
}
func (t *transaction) subject() string {
	if len(t.events) == 0 {
		return "comments: update resources"
	}
	if len(t.events) > 1 {
		return fmt.Sprintf("comments: batch %d events", len(t.events))
	}
	e := t.events[0].event
	// Cache.Log uses ASCII RS to delimit commits.
	return "comments: " + strings.ReplaceAll(e.Kind+" "+e.CommentID, "\x1e", `\x1e`)
}
func (t *transaction) prepare(tip *snapshot) ([]git.FileChange, error) {
	m, err := tip.manifest()
	if err != nil {
		return nil, err
	}
	out := &transaction{snapshot: &snapshot{files: map[string][]byte{}}, changes: maps.Clone(t.changes)}
	for _, item := range t.events {
		key := digest(item.tenant)
		cur := m.Tenants[key]
		cur.ID = item.tenant
		cur.Last++
		m.Tenants[key] = cur
		item.event.Sequence = cur.Last
		path := eventPath(item.tenant, cur.Last)
		if _, ok := tip.files[path]; ok {
			return nil, fmt.Errorf("duplicate event at %s", path)
		}
		if err := out.set(path, item.event); err != nil {
			return nil, err
		}
	}
	if err := out.set(manifestPath, m); err != nil {
		return nil, err
	}
	files := make([]git.FileChange, 0, len(out.changes))
	for _, key := range slices.Sorted(maps.Keys(out.changes)) {
		files = append(files, out.changes[key])
	}
	return files, nil
}
func (s *stream) push(ctx context.Context, base string, files []git.FileChange, msg string) (string, error) {
	author := git.Signature{Name: "Git comments", Email: "comments@git.invalid"}
	if base == "" {
		return s.Cache.CreateOrphan(ctx, s.Repository, git.OrphanOptions{Branch: s.Branch, Author: author, Message: msg, Files: files})
	}
	res, err := s.Cache.Apply(ctx, s.Repository, git.ChangeRequest{Branch: s.Branch, Base: "refs/heads/" + s.Branch, BaseSHA: base, UpdateExisting: true, Author: author, Message: msg, Files: files})
	return res.CommitSHA, err
}
