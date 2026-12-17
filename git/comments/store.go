package comments

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

type request struct {
	ID      string `json:"requestId"`
	Hash    string `json:"requestHash"`
	Comment string `json:"commentId"`
}

func valid(id string) bool {
	return id != "" && utf8.ValidString(id) && id != "." && id != ".." && !strings.ContainsAny(id, "/\\\x00\r\n")
}
func threadPath(tenant, id string) string { return prefix(tenant) + "threads/" + id + ".json" }
func eventPath(tenant string, n int64) string {
	return fmt.Sprintf("%sevents/%012d.json", prefix(tenant), n)
}
func (s *Store) Get(ctx context.Context, tenant, id string) (Comment, error) {
	v, err := s.view(ctx)
	if err != nil {
		return Comment{}, err
	}
	return v.thread(tenant, id)
}
func (v *snapshot) thread(tenant, id string) (Comment, error) {
	if tenant == "" || !valid(id) {
		return Comment{}, ErrInvalid
	}
	var root Comment
	if err := v.get(threadPath(tenant, id), &root); err != nil {
		return root, err
	}
	if root.ID != id || root.TenantID != tenant || root.Version < 1 {
		return Comment{}, fmt.Errorf("%w: corrupt thread %s", ErrInvalid, id)
	}
	return root, nil
}
func (s *Store) write(ctx context.Context, fn func(*Store) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.tx != nil {
		return fn(s)
	}
	return s.Transaction(ctx, func(tx *Store) error { return fn(tx) })
}
func (s *Store) Create(ctx context.Context, root Comment, key, hash string, e Event) (out Comment, err error) {
	if key == "" || hash == "" || !utf8.ValidString(key) || !utf8.ValidString(hash) {
		return out, ErrInvalid
	}
	if root.Version != 1 || !valid(root.ID) || !utf8.ValidString(root.TenantID) {
		return out, ErrInvalid
	}
	path := prefix(root.TenantID) + "requests/" + digest(key) + ".json"
	err = s.write(ctx, func(tx *Store) error {
		var prev request
		if err := tx.tx.get(path, &prev); err == nil {
			if prev.ID != key || prev.Hash != hash {
				return ErrConflict
			}
			var readErr error
			out, readErr = tx.Get(ctx, root.TenantID, prev.Comment)
			return readErr
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		if _, exists := tx.tx.files[threadPath(root.TenantID, root.ID)]; exists {
			return ErrConflict
		}
		if err := tx.tx.save(root, pending{event: e, author: root.Author, body: root.Body}); err != nil {
			return err
		}
		out = root
		return tx.tx.set(path, request{key, hash, root.ID})
	})
	if err != nil {
		return Comment{}, err
	}
	return out, nil
}
func (tx *transaction) save(root Comment, item pending) error {
	e := item.event
	if !valid(root.ID) || root.TenantID == "" || root.Target.ScopeURI == "" || root.Target.URI == "" || root.ID != e.CommentID || e.Kind == "" || (root.Phase == Final) != (root.Outcome != nil) {
		return ErrInvalid
	}
	if err := tx.set(threadPath(root.TenantID, root.ID), root); err != nil {
		return err
	}
	item.tenant = root.TenantID
	if item.author.ID == "" {
		item.author = e.Actor
	}
	tx.events = append(tx.events, item)
	return nil
}
func (s *Store) Mutate(ctx context.Context, tenant, id string, expected int64, fn func(Comment) (Change, error)) (out Comment, err error) {
	err = s.write(ctx, func(tx *Store) error {
		root, err := tx.Get(ctx, tenant, id)
		if err != nil {
			return err
		}
		if root.Version != expected {
			return ErrConflict
		}
		originalMessages := slices.Clone(root.Messages)
		change, err := fn(root)
		if err != nil {
			return err
		}
		out = change.Comment
		if out.Version != expected+1 || out.TenantID != tenant || out.ID != id || out.Target.ScopeURI != root.Target.ScopeURI {
			return ErrInvalid
		}
		if out.Messages, err = applyMessages(originalMessages, change); err != nil {
			return err
		}
		if change.Attachment != nil {
			out.Attachments = append(out.Attachments, *change.Attachment)
		}
		item := pending{event: change.Event}
		switch {
		case change.Message != nil:
			item.author, item.body = change.Message.Author, change.Message.Body
		case len(change.EditMessages) > 0:
			var bodies []string
			for _, edit := range change.EditMessages {
				bodies = append(bodies, edit.Body)
			}
			item.body = strings.Join(bodies, "\n\n")
		case out.Body != root.Body:
			item.body = out.Body
		}
		return tx.tx.save(out, item)
	})
	if err != nil {
		return Comment{}, err
	}
	return out, nil
}

// applyMessages validates deletions against the messages before the mutation callback ran.
func applyMessages(original []Message, change Change) ([]Message, error) {
	messages := slices.Clone(change.Comment.Messages)
	for _, m := range change.EditMessages {
		i := slices.IndexFunc(messages, func(x Message) bool { return x.ID == m.ID })
		if i < 0 {
			return nil, fmt.Errorf("%w: message %s of comment %s", ErrNotFound, m.ID, change.Comment.ID)
		}
		messages[i] = m
	}
	if id := change.DeleteMessageID; id != "" {
		matches := func(x Message) bool { return x.ID == id }
		if !slices.ContainsFunc(original, matches) {
			return nil, fmt.Errorf("%w: message %s of comment %s", ErrNotFound, id, change.Comment.ID)
		}
		messages = slices.DeleteFunc(messages, matches)
	}
	if change.Message != nil {
		messages = append(messages, *change.Message)
	}
	return messages, nil
}
func (s *Store) Events(ctx context.Context, tenant, scope string, after int64, limit int) ([]Event, error) {
	return s.events(ctx, tenant, &scope, after, limit)
}

// TenantEvents reads the tenant's sequence across all scopes for background consumers.
func (s *Store) TenantEvents(ctx context.Context, tenant string, after int64, limit int) ([]Event, error) {
	if tenant == "" || after < 0 || limit <= 0 {
		return nil, ErrInvalid
	}
	return s.events(ctx, tenant, nil, after, limit)
}

func (s *Store) events(ctx context.Context, tenant string, scope *string, after int64, limit int) ([]Event, error) {
	v, err := s.view(ctx)
	if err != nil {
		return nil, err
	}
	m, err := v.manifest()
	if err != nil {
		return nil, err
	}
	events := []Event{}
	for n := after; n < m.Tenants[digest(tenant)].Last && len(events) < limit; {
		n++
		var e Event
		if err := v.get(eventPath(tenant, n), &e); err != nil {
			return nil, fmt.Errorf("event %d: %w", n, err)
		}
		if e.Sequence != n {
			return nil, fmt.Errorf("invalid event sequence %d at %d", e.Sequence, n)
		}
		if scope == nil {
			events = append(events, e)
			continue
		}
		thread, err := v.thread(tenant, e.CommentID)
		if err != nil {
			return nil, err
		}
		if thread.Target.ScopeURI == *scope {
			events = append(events, e)
		}
	}
	return events, nil
}
