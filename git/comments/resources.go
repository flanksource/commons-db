package comments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/git"
)

func marker(p Principal, id string) string {
	return prefix(p.TenantID) + "reads/" + digest(p.Actor.Kind+"\x00"+p.Actor.ID) + "/" + id + ".json"
}
func (s *Store) MarkRead(ctx context.Context, p Principal, m ReadMarker) (ReadMarker, error) {
	err := s.write(ctx, func(tx *Store) error {
		root, err := tx.Get(ctx, p.TenantID, m.CommentID)
		if err != nil {
			return err
		}
		if m.Version < 1 || m.Version > root.Version {
			return ErrInvalid
		}
		key := marker(p, m.CommentID)
		var old ReadMarker
		if err := tx.tx.get(key, &old); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if old.Version >= m.Version {
			m = old
			return nil
		}
		return tx.tx.set(key, m)
	})
	return m, err
}
func (s *Store) ReadMarkers(ctx context.Context, p Principal, ids []string) ([]ReadMarker, error) {
	v, err := s.view(ctx)
	if err != nil {
		return nil, err
	}
	out := []ReadMarker{}
	for _, id := range ids {
		if !valid(id) {
			return nil, ErrInvalid
		}
		var m ReadMarker
		if err := v.get(marker(p, id), &m); errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}
func facet(values []string, value string) bool {
	in, ex := SplitFacet(values)
	return (len(in) == 0 || slices.Contains(in, value)) && !slices.Contains(ex, value)
}

// regionSelector inspects raw fields only, so any valid JSON selector decodes.
func regionSelector(selector json.RawMessage) (bool, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(selector), []byte("{")) {
		return false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(selector, &fields); err != nil {
		return false, err
	}
	var kind string
	return json.Unmarshal(fields["kind"], &kind) == nil && kind == "region", nil
}
func kind(t Target) (string, error) {
	if region, err := regionSelector(t.Selector); err != nil {
		return "", err
	} else if region {
		return "image", nil
	}
	if !strings.HasPrefix(t.URI, t.ScopeURI+"/files/") {
		return "page", nil
	}
	switch strings.ToLower(path.Ext(t.URI)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".bmp", ".svg":
		return "image", nil
	}
	return "file", nil
}
func beneath(uri, dir string) bool {
	dir = strings.TrimRight(dir, "/")
	return dir == "" || uri == dir || strings.HasPrefix(uri, dir+"/")
}
func matches(root Comment, f Filter) (bool, error) {
	t := root.Target
	if root.DeletedAt != nil || t.ScopeURI != f.ScopeURI || root.ID <= f.After || (f.TargetURI != "" && f.TargetURI != t.URI) || !beneath(t.URI, f.TargetPrefix) {
		return false, nil
	}
	k, err := kind(t)
	return facet(f.Kind, k) && facet(f.Author, root.Author.ID) && facet(f.Phase, string(root.Phase)) && facet(f.Status, root.Status), err
}
func (s *Store) List(ctx context.Context, tenant string, f Filter) ([]Comment, error) {
	page, err := s.Page(ctx, Principal{TenantID: tenant}, f)
	return page.Items, err
}
func (s *Store) Page(ctx context.Context, p Principal, f Filter) (Page, error) {
	page := Page{Items: []Comment{}, Read: []ReadMarker{}, Limit: f.Limit, Offset: f.Offset}
	v, err := s.view(ctx)
	if err != nil {
		return page, err
	}
	if s.tx != nil {
		v.index()
	} else {
		v.indexOnce.Do(v.index)
	}
	if v.indexErr != nil {
		return page, v.indexErr
	}
	for _, id := range v.byScope[scopeKey{p.TenantID, f.ScopeURI}] {
		root, err := v.thread(p.TenantID, id)
		if err != nil {
			return page, err
		}
		if match, err := matches(root, f); err != nil {
			return page, err
		} else if !match {
			continue
		}
		var m ReadMarker
		if err := v.get(marker(p, root.ID), &m); err != nil && !errors.Is(err, ErrNotFound) {
			return page, err
		}
		if f.Unread && m.Version >= root.Version {
			continue
		}
		page.Total++
		if page.Total <= int64(f.Offset) || len(page.Items) >= f.Limit {
			continue
		}
		page.Items = append(page.Items, root)
		if m.Version > 0 {
			page.Read = append(page.Read, m)
		}
	}
	return page, nil
}
func blobPath(tenant, id string) string { return prefix(tenant) + "attachments/" + id }
func (s *Store) Put(ctx context.Context, tenant, id string, data []byte) error {
	if !valid(id) || tenant == "" || len(data) == 0 {
		return ErrInvalid
	}
	return s.write(ctx, func(tx *Store) error {
		key := blobPath(tenant, id)
		if _, ok := tx.tx.files[key]; ok {
			return ErrConflict
		}
		tx.tx.stage(git.FileChange{Path: key, Content: bytes.Clone(data)})
		return nil
	})
}
func (s *Store) Delete(ctx context.Context, tenant, id string) error {
	if !valid(id) || tenant == "" {
		return ErrInvalid
	}
	return s.write(ctx, func(tx *Store) error {
		key := blobPath(tenant, id)
		if _, ok := tx.tx.files[key]; !ok {
			return ErrNotFound
		}
		tx.tx.stage(git.FileChange{Path: key, Delete: true})
		return nil
	})
}
func (s *Store) Open(ctx context.Context, tenant, id string) (io.ReadCloser, error) {
	if !valid(id) || tenant == "" {
		return nil, ErrInvalid
	}
	v, err := s.view(ctx)
	if err != nil {
		return nil, err
	}
	data, ok, err := s.content(ctx, v, blobPath(tenant, id))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}
