package search

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/clicky/cache/collection/textindex"
)

// Kind is the kind of thing a hit is, and what a caller filters and authorizes by.
type Kind string

const (
	KindIssue       Kind = "issue"
	KindPullRequest Kind = "pull-request"
	KindCommit      Kind = "commit"
	KindRequirement Kind = "requirement"
	KindTest        Kind = "test"
)

// Kinds are the reference kinds. Their hits are grouped first, in this order, before any other kind a host's sources
// answer, in the order of the sources.
var Kinds = []Kind{KindIssue, KindPullRequest, KindCommit, KindRequirement, KindTest}

// Hit is one thing a source found. ID is how it is written (an issue key, #12, a short SHA). Known marks a hit
// the host already knew about (an issue its specs cite); Live a hit read from the provider because the text named
// it exactly. A live lookup that failed is kept as a hit carrying its Error.
type Hit struct {
	Kind           Kind       `json:"kind"`
	Source         string     `json:"source"`
	ID             string     `json:"id"`
	Title          string     `json:"title,omitempty"`
	Subtitle       string     `json:"subtitle,omitempty"`
	Meta           string     `json:"meta,omitempty"`
	Status         string     `json:"status,omitempty"`
	StatusCategory string     `json:"statusCategory,omitempty"`
	Author         string     `json:"author,omitempty"`
	Date           *time.Time `json:"date,omitempty"`
	URL            string     `json:"url,omitempty"`
	Repository     string     `json:"repository,omitempty"`
	Number         int        `json:"number,omitempty"`
	SHA            string     `json:"sha,omitempty"`
	Base           string     `json:"base,omitempty"`
	Head           string     `json:"head,omitempty"`
	Known          bool       `json:"known,omitempty"`
	Live           bool       `json:"live,omitempty"`
	Error          string     `json:"error,omitempty"`
	// Labels are what the host attached to the hit's source (e.g. the connection a repository was opened from), so
	// it can link the hit into its own pages.
	Labels map[string]string `json:"labels,omitempty"`
	// Record is the record a CollectionSource found, for its host.
	Record any `json:"-"`
}

// Query is what a source is asked: the text, the references Classify detected in it, and how many hits to keep.
// Approximate asks a source that can for misspelled words too.
type Query struct {
	Text        string
	Approximate bool
	Refs        []Ref
	Limit       int
}

// Ref returns the first detected reference of one of kinds.
func (q Query) Ref(kinds ...RefKind) (Ref, bool) {
	index := slices.IndexFunc(q.Refs, func(ref Ref) bool { return slices.Contains(kinds, ref.Kind) })
	if index < 0 {
		return Ref{}, false
	}
	return q.Refs[index], true
}

// Source searches one kind of thing in one place.
type Source interface {
	Name() string
	Kind() Kind
	Search(ctx context.Context, query Query) ([]Hit, error)
}

// ErrUnsupported is a source's error when its provider cannot answer the kind at all (pull requests on a plain git
// remote): the source is reported as skipped, not failed.
var ErrUnsupported = errors.New("not supported by this provider")

// Degraded is a source's error when the hits it returns with it stand, but were not found as well as they could be.
type Degraded struct{ Err error }

func (d *Degraded) Error() string { return d.Err.Error() }
func (d *Degraded) Unwrap() error { return d.Err }

// SourceResult is how one source fared: Skipped says why it was not searched (filtered out, not authorized, not
// supported), Error why its search failed, Warning what its hits lack (Degraded).
type SourceResult struct {
	Name    string `json:"name"`
	Kind    Kind   `json:"kind"`
	Hits    int    `json:"hits"`
	Skipped string `json:"skipped,omitempty"`
	Error   string `json:"error,omitempty"`
	Warning string `json:"warning,omitempty"`
}

// Result is a search's hits, grouped by kind (see Kinds), and every source's outcome.
type Result struct {
	Hits    []Hit          `json:"hits"`
	Sources []SourceResult `json:"sources"`
}

// Options are one search. Kinds limits the kinds searched (nil = all). Authorize, when set, is asked once per
// kind; a refused kind is skipped with the refusal as the reason. Limit caps each kind's hits (<= 0 means 20).
// Approximate also matches misspelled words, in the sources that can.
type Options struct {
	Text        string
	Approximate bool
	Kinds       []Kind
	Limit       int
	Authorize   func(context.Context, Kind) error
}

const defaultLimit = 20

// Search classifies the text once, runs every source of an admitted kind concurrently, and ranks each kind's hits:
// live lookups first, then exact ID, ID prefix, ID or title substring, anything else a source kept, ties by ID; a kind
// only Ranked sources answer keeps their order. A source's failure is recorded on its SourceResult and never fails the others; text under two characters searches
// nothing.
func Search(ctx context.Context, sources []Source, options Options) Result {
	text := strings.TrimSpace(options.Text)
	limit := options.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	query := Query{Text: text, Approximate: options.Approximate, Refs: Classify(text), Limit: limit}
	kinds := kindsOf(sources)
	admitted := admittedKinds(ctx, kinds, options)
	results := make([]SourceResult, len(sources))
	found := make([][]Hit, len(sources))
	var wg sync.WaitGroup
	for i, source := range sources {
		results[i] = SourceResult{Name: source.Name(), Kind: source.Kind()}
		if reason, ok := admitted[source.Kind()]; !ok || reason != "" {
			results[i].Skipped = cmpOr(reason, "kind not requested")
			continue
		}
		if len(text) < 2 {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			hits, err := source.Search(ctx, query)
			var degraded *Degraded
			if errors.As(err, &degraded) {
				results[i].Warning, err = degraded.Error(), nil
			}
			switch {
			case errors.Is(err, ErrUnsupported):
				results[i].Skipped = err.Error()
			case err != nil:
				results[i].Error = err.Error()
			default:
				for j := range hits {
					hits[j].Kind, hits[j].Source = source.Kind(), source.Name()
				}
				found[i] = hits
			}
		}()
	}
	wg.Wait()
	result := Result{Hits: []Hit{}, Sources: results}
	for _, kind := range kinds {
		var hits []Hit
		ranked := true
		for i, source := range sources {
			if source.Kind() == kind {
				keeps, ok := source.(Ranked)
				ranked = ranked && ok && keeps.Ranked()
				hits = append(hits, found[i]...)
			}
		}
		if !ranked {
			sortHits(hits, text)
		}
		hits = uniqueHits(hits)
		if len(hits) > limit {
			hits = hits[:limit]
		}
		result.Hits = append(result.Hits, hits...)
	}
	for i := range results {
		results[i].Hits = countHits(result.Hits, results[i].Name, results[i].Kind)
	}
	return result
}

// admittedKinds maps each kind to "" when it is searched, or to why it is not; a kind absent from the map was not
// requested.
func admittedKinds(ctx context.Context, kinds []Kind, options Options) map[Kind]string {
	admitted := map[Kind]string{}
	for _, kind := range kinds {
		if options.Kinds != nil && !slices.Contains(options.Kinds, kind) {
			continue
		}
		admitted[kind] = ""
		if options.Authorize != nil {
			if err := options.Authorize(ctx, kind); err != nil {
				admitted[kind] = fmt.Sprintf("not authorized: %v", err)
			}
		}
	}
	return admitted
}

// kindsOf are the kinds sources answer, in the order their hits are grouped.
func kindsOf(sources []Source) []Kind {
	kinds := slices.Clone(Kinds)
	for _, source := range sources {
		if !slices.Contains(kinds, source.Kind()) {
			kinds = append(kinds, source.Kind())
		}
	}
	return slices.DeleteFunc(kinds, func(kind Kind) bool {
		return !slices.ContainsFunc(sources, func(source Source) bool { return source.Kind() == kind })
	})
}

func countHits(hits []Hit, source string, kind Kind) int {
	count := 0
	for _, hit := range hits {
		if hit.Source == source && hit.Kind == kind {
			count++
		}
	}
	return count
}

func cmpOr(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// Matches reports whether any value holds text, case-insensitively: the free-text filter sources apply. A `%` in
// text stands for any characters (textindex.Text).
func Matches(text string, values ...string) bool {
	if strings.ContainsRune(text, textindex.Wildcard) {
		var doc textindex.Doc
		for _, value := range values {
			doc.Fields = append(doc.Fields, textindex.Field{Text: value})
		}
		return textindex.Parse(text).Match(doc)
	}
	folded := strings.ToLower(strings.TrimSpace(text))
	return folded != "" && slices.ContainsFunc(values, func(value string) bool { return strings.Contains(strings.ToLower(value), folded) })
}

// sortHits orders hits by rank, ties by ID.
func sortHits(hits []Hit, text string) {
	folded := strings.ToLower(text)
	rank := func(hit Hit) int {
		id := strings.ToLower(hit.ID)
		switch {
		case hit.Live:
			return 0
		case id == folded:
			return 1
		case strings.HasPrefix(id, folded):
			return 2
		case strings.Contains(id, folded), strings.Contains(strings.ToLower(hit.Title), folded):
			return 3
		}
		return 4
	}
	slices.SortStableFunc(hits, func(a, b Hit) int {
		if d := rank(a) - rank(b); d != 0 {
			return d
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// uniqueHits drops later duplicates of the same kind and source, using the full SHA for commits and the ID for other
// hits.
func uniqueHits(hits []Hit) []Hit {
	seen := map[string]bool{}
	return slices.DeleteFunc(hits, func(hit Hit) bool {
		id := hit.ID
		if hit.Kind == KindCommit && hit.SHA != "" {
			id = strings.ToLower(hit.SHA)
		}
		key := string(hit.Kind) + "\x00" + hit.Source + "\x00" + id
		if seen[key] {
			return true
		}
		seen[key] = true
		return false
	})
}

// Failed is a source that could not be opened (a repository the host could not resolve): searching it fails with
// err, so the failure is reported on its SourceResult instead of hiding the source.
func Failed(name string, kind Kind, err error) Source {
	return failed{name: name, kind: kind, err: err}
}

type failed struct {
	name string
	kind Kind
	err  error
}

func (f failed) Name() string                                 { return f.name }
func (f failed) Kind() Kind                                   { return f.kind }
func (f failed) Search(context.Context, Query) ([]Hit, error) { return nil, f.err }
