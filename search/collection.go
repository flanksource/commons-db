package search

import (
	"context"

	"github.com/flanksource/clicky/cache/collection"
)

// Ranked is a Source that says whether its hits are already in the order they rank. Hits of a kind only Ranked sources answer keep
// that order, one source after another.
type Ranked interface {
	Source
	Ranked() bool
}

// CollectionSource searches one scope of a clicky collection through its text indexes (collection.TextOptions), as
// hits of SourceKind carrying their Record. Filters narrow it by the collection's indexes.
type CollectionSource[T any] struct {
	Collection *collection.Collection[T]
	SourceName string
	SourceKind Kind
	Scope      string
	Filters    map[string][]string
	Hit        func(T) Hit
}

func (s CollectionSource[T]) Name() string { return cmpOr(s.SourceName, string(s.SourceKind)) }
func (s CollectionSource[T]) Kind() Kind   { return s.SourceKind }
func (CollectionSource[T]) Ranked() bool   { return true }

func (s CollectionSource[T]) Search(ctx context.Context, query Query) ([]Hit, error) {
	page, err := s.Collection.Query(ctx, collection.Query[T]{Scopes: []string{s.Scope}, Filters: s.Filters, Text: query.Text, Approximate: query.Approximate, Limit: query.Limit})
	if err != nil {
		return nil, err
	}
	hits := make([]Hit, len(page.Items))
	for i, item := range page.Items {
		hits[i] = s.Hit(item)
		hits[i].Record = item
	}
	return hits, nil
}
