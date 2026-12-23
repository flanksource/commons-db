package fulltext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/flanksource/clicky/cache/collection/textindex"

	"github.com/flanksource/commons-db/search"
)

// maxWords bounds what a pasted text searches for.
const maxWords = 100

func queryWords(text string) []string {
	var words []string
	seen := map[string]bool{}
	for word := range strings.FieldsSeq(prose(text)) {
		if !seen[word] && len(words) < maxWords {
			seen[word] = true
			words = append(words, word)
		}
	}
	return words
}

func quoted(text string) string { return `"` + strings.ReplaceAll(text, `"`, `""`) + `"` }

// everyWord is the FTS5 expression of the docs holding a word of each group, the last possibly unfinished.
func everyWord(groups [][]string) string {
	all := make([]string, len(groups))
	for at, group := range groups {
		all[at] = "(" + anyWord(group) + ")"
		if at == len(groups)-1 && len(group) == 1 {
			all[at] = quoted(group[0]) + "*"
		}
	}
	return strings.Join(all, " AND ")
}

func anyWord(words []string) string {
	any := make([]string, len(words))
	for at, word := range words {
		any[at] = quoted(word)
	}
	return strings.Join(any, " OR ")
}

// titleWeight is how much more a word in the title counts than one in the body.
const titleWeight = 2.0

// match returns the docs an FTS5 expression finds, best first.
func (i *Index) match(ctx context.Context, q Query, expression string) ([]ranked, error) {
	return i.ranking(ctx, `SELECT docs.id, -bm25(words, ?, 1.0) AS score FROM words JOIN docs ON docs.id = words.rowid
		WHERE words MATCH ? AND docs.scope = ? AND docs.kind = ? ORDER BY score DESC, docs.key`, titleWeight, expression, q.Scope, q.Kind)
}

// corrected replaces each word no doc holds by the ones it may be a misspelling of, and reports whether there are any.
func (i *Index) corrected(ctx context.Context, words []string) ([][]string, bool, error) {
	groups := make([][]string, len(words))
	var unknown []int
	for at, word := range words {
		groups[at] = []string{word}
		expression := quoted(word)
		if at == len(words)-1 {
			expression += "*"
		}
		var held bool
		if err := i.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM words WHERE words MATCH ?)", expression).Scan(&held); err != nil {
			return nil, false, fmt.Errorf("look up a word: %w", err)
		}
		if !held {
			unknown = append(unknown, at)
		}
	}
	if len(unknown) == 0 {
		return groups, false, nil
	}
	rows, err := i.db.QueryContext(ctx, "SELECT term FROM terms ORDER BY term")
	if err != nil {
		return nil, false, fmt.Errorf("read the known words: %w", err)
	}
	defer func() { _ = rows.Close() }()
	near := map[int][]string{}
	for rows.Next() {
		var term string
		if err := rows.Scan(&term); err != nil {
			return nil, false, fmt.Errorf("read the known words: %w", err)
		}
		for _, at := range unknown {
			if textindex.Misspelled(words[at], term) {
				near[at] = append(near[at], term)
			}
		}
	}
	for at, terms := range near {
		groups[at] = terms
	}
	return groups, len(near) != 0, rows.Err()
}

// trigram is the fewest characters the index of parts can look up.
const trigram = 3

func long(texts []string) []string {
	return slices.DeleteFunc(slices.Clone(texts), func(text string) bool { return utf8.RuneCountInString(text) < trigram })
}

// named returns the docs whose id the text is, GUIDs included.
func (i *Index) named(ctx context.Context, q Query) ([]int64, error) {
	found, err := i.ranking(ctx, "SELECT id, 1 FROM docs WHERE scope = ? AND kind = ? AND lower(key) = lower(?) ORDER BY key", q.Scope, q.Kind, strings.TrimSpace(q.Text))
	return idsOf(found), err
}

// containing returns the docs whose id, title or body hold each of the text's words as written, wherever, those whose id
// begins with the text first. words are the text's: the index of parts cannot look up the short ones, which are looked
// for in the docs it finds.
func (i *Index) containing(ctx context.Context, q Query, words []string) ([]int64, error) {
	text := strings.TrimSpace(guids.ReplaceAllString(q.Text, " "))
	seen := map[string]bool{}
	parts := slices.DeleteFunc(long(strings.Fields(text)), func(part string) bool {
		part = strings.ToLower(part) // the index of parts ignores case
		repeated := seen[part]
		seen[part] = true
		return repeated
	})
	if len(parts) == 0 {
		return nil, nil
	}
	parts = parts[:min(len(parts), maxWords)]
	for at, part := range parts {
		parts[at] = quoted(part)
	}
	short := slices.DeleteFunc(slices.Clone(words), func(word string) bool { return utf8.RuneCountInString(word) >= trigram })
	rows, err := i.db.QueryContext(ctx, `SELECT docs.id, lower(substr(docs.key, 1, length(?1))) = lower(?1) AS begins,
		CASE WHEN ?6 THEN docs.key || ' ' || docs.title || ' ' || docs.body ELSE '' END
		FROM parts JOIN docs ON docs.id = parts.rowid WHERE parts MATCH ?2 AND docs.scope = ?3 AND docs.kind = ?4
		ORDER BY begins DESC, CASE WHEN begins THEN docs.key END, bm25(parts, ?5, 1.0), docs.key`, text, strings.Join(parts, " AND "), q.Scope, q.Kind, titleWeight, len(short) != 0)
	if err != nil {
		return nil, fmt.Errorf("search the parts of words: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		var begins bool
		var held string
		if err := rows.Scan(&id, &begins, &held); err != nil {
			return nil, fmt.Errorf("search the parts of words: %w", err)
		}
		held = strings.ToLower(held)
		if !slices.ContainsFunc(short, func(word string) bool { return !strings.Contains(held, word) }) {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// searchPattern reads the docs holding the pattern's longer literals, or every one when it has none, and matches them.
func (i *Index) searchPattern(ctx context.Context, q Query) ([]search.Hit, error) {
	pattern := textindex.Parse(q.Text)
	if pattern.IsZero() {
		return []search.Hit{}, nil
	}
	statement, args := "SELECT hit, body FROM docs WHERE scope = ? AND kind = ?", []any{q.Scope, q.Kind}
	if parts := long(pattern.Segments()); len(parts) != 0 {
		for at, part := range parts {
			parts[at] = quoted(part)
		}
		statement, args = statement+" AND id IN (SELECT rowid FROM parts WHERE parts MATCH ?)", append(args, strings.Join(parts, " AND "))
	}
	rows, err := i.db.QueryContext(ctx, statement+" ORDER BY key", args...)
	if err != nil {
		return nil, fmt.Errorf("search the full-text index: %w", err)
	}
	defer func() { _ = rows.Close() }()
	hits := []search.Hit{}
	for rows.Next() && (q.Limit <= 0 || len(hits) < q.Limit) {
		var raw, body string
		var hit search.Hit
		if err := rows.Scan(&raw, &body); err != nil {
			return nil, fmt.Errorf("read the full-text index: %w", err)
		}
		if err := json.Unmarshal([]byte(raw), &hit); err != nil {
			return nil, fmt.Errorf("read the full-text index: %w", err)
		}
		if pattern.Match(textindex.Doc{Fields: []textindex.Field{{Text: hit.ID}, {Text: hit.Title}, {Text: body}}}) {
			hits = append(hits, hit)
		}
	}
	return hits, rows.Err()
}

// ranked is a doc, or a part of one, with how well it answers: scores of one ranking compare with each other only.
type ranked struct {
	id    int64
	score float64
}

func idsOf(ranking []ranked) []int64 {
	ids := make([]int64, len(ranking))
	for at, r := range ranking {
		ids[at] = r.id
	}
	return ids
}

func (i *Index) ranking(ctx context.Context, statement string, args ...any) ([]ranked, error) {
	rows, err := i.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("search the full-text index: %w", err)
	}
	var found []ranked
	for rows.Next() {
		var r ranked
		if err := rows.Scan(&r.id, &r.score); err != nil {
			return nil, errors.Join(fmt.Errorf("read the full-text index: %w", err), rows.Close())
		}
		found = append(found, r)
	}
	return found, errors.Join(rows.Err(), rows.Close())
}
